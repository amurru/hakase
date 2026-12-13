import { ref, onUnmounted, readonly } from 'vue'
import { apiFetch, ApiError } from '@/lib/api'
import { useAppStore } from '@/stores/app'
import { parseSidekickEvent, type SidekickNote } from '@/lib/sidekick'

export interface ChatMessage {
  id: string
  role: 'user' | 'agent'
  content: string
  thinking: string
  timestamp: number
  // Server-side position in the persisted transcript (history loads only;
  // live-streamed messages get it on the next reload). Used to align the
  // restore dialog's snapshot with the message it rewinds to.
  sequence?: number
  attachments?: Array<{ name: string; path: string; mime: string; label: string }>
}

export interface SSEApproval {
  id: string
  session_id?: string
  tool: string
  risk: string
  reason: string
  command: string
}

export interface SSEClarify {
  id: string
  session_id?: string
  question: string
  choices: string[]
  multi_select: boolean
}

export interface SSEUsage {
  // tokens is the latest model call's total: the best available measure of
  // context in use.
  tokens: number
  cached?: number
  // percent is a legacy wire slot (always 0 from the driver); never context
  // fill. Kept in the type so old payloads parse; do not read it.
  percent: number
  // context_window is the active model's context window in tokens (additive
  // field; absent on older servers). Context fill = tokens / context_window.
  context_window?: number
  cost_usd?: number
  budget_pct?: number
}

export function useSSE(sessionId: () => string | null) {
  const messages = ref<ChatMessage[]>([])
  const isStreaming = ref(false)
  const connected = ref(false)
  const lastError = ref<string | null>(null)
  // Sidekick advisory notes: quiet inline chips, never notifications.
  const sidekickNotes = ref<SidekickNote[]>([])

  // Event callbacks (set by consumer)
  let onApproval: ((data: SSEApproval) => void) | null = null
  let onApprovalTimeout: ((id: string) => void) | null = null
  let onClarify: ((data: SSEClarify) => void) | null = null
  let onClarifyTimeout: ((data: { id: string }) => void) | null = null
  let onLog: ((line: string) => void) | null = null
  let onTask: ((data: Record<string, unknown>) => void) | null = null
  let onDelegation: ((data: Record<string, unknown>) => void) | null = null
  let onCron: ((data: Record<string, unknown>) => void) | null = null
  let onGraph: ((data: Record<string, unknown>) => void) | null = null

  let eventSource: EventSource | null = null
  let reconnectTimer: ReturnType<typeof setTimeout> | null = null
  let reconnectDelay = 1000
  let doneReceived = false

  const appStore = useAppStore()

  function appendToLastAgent(delta: { content?: string; thinking?: string }) {
    const lastMsg = messages.value[messages.value.length - 1]
    if (lastMsg && lastMsg.role === 'agent') {
      if (delta.content) lastMsg.content += delta.content
      if (delta.thinking) lastMsg.thinking += delta.thinking
    }
  }

  function ensureAgentMessage() {
    const lastMsg = messages.value[messages.value.length - 1]
    if (!lastMsg || lastMsg.role !== 'agent') {
      messages.value.push({
        id: `stream-${Date.now()}`,
        role: 'agent',
        content: '',
        thinking: '',
        timestamp: Date.now(),
      })
    }
  }

  function connect(sid: string) {
    if (eventSource) {
      eventSource.close()
    }

    doneReceived = false
    appStore.setConnectionStatus('connecting')

    // EventSource uses cookie-based auth (HttpOnly cookie sent automatically)
    eventSource = new EventSource(`/api/sessions/${sid}/stream`)

    eventSource.onopen = () => {
      connected.value = true
      lastError.value = null
      reconnectDelay = 1000
      appStore.setConnectionStatus('connected')
    }

    eventSource.onerror = () => {
      connected.value = false
      appStore.setConnectionStatus('disconnected')

      if (!doneReceived) {
        scheduleReconnect(sid)
      }
    }

    // stream events: progressive content/thinking deltas
    eventSource.addEventListener('stream', (e) => {
      try {
        const data = JSON.parse(e.data)
        ensureAgentMessage()
        appendToLastAgent({
          content: data.content ?? undefined,
          thinking: data.thinking ?? undefined,
        })
        isStreaming.value = true
      } catch {
        // ignore parse errors
      }
    })

    // message events: complete message (for final content)
    eventSource.addEventListener('message', (e) => {
      try {
        const data = JSON.parse(e.data)
        ensureAgentMessage()
        appendToLastAgent({
          content: data.content ?? undefined,
          thinking: data.thinking ?? undefined,
        })
      } catch {
        // ignore
      }
    })

    // log events: agent execution logs
    eventSource.addEventListener('log', (e) => {
      try {
        const data = JSON.parse(e.data)
        onLog?.(typeof data === 'string' ? data : data.line ?? JSON.stringify(data))
      } catch {
        // ignore
      }
    })

    // done event: agent run finished
    eventSource.addEventListener('done', () => {
      doneReceived = true
      isStreaming.value = false
      eventSource?.close()
      eventSource = null
      appStore.setConnectionStatus('connected')
    })

    // usage event: context usage update
    eventSource.addEventListener('usage', (e) => {
      try {
        // The stream may still be open after the user switched to a new
        // chat: its late events must not update the new session's meter.
        if (sessionId() !== sid) return
        const data: SSEUsage = JSON.parse(e.data)
        // tokens is the latest call's total and context_window the model's
        // window (when the server knows it) - the store derives the chip
        // percent from the two. The legacy percent field is ignored.
        appStore.noteLiveUsage()
        appStore.setContextUsage(data.tokens, data.context_window)
        appStore.setTotalTokens(data.tokens)
        appStore.setCachedTokens(typeof data.cached === 'number' ? data.cached : 0)
        appStore.setCostMeter(data.cost_usd ?? -1, data.budget_pct ?? -1)
      } catch {
        // ignore
      }
    })

    // approval event: agent requests approval
    eventSource.addEventListener('approval', (e) => {
      try {
        const data: SSEApproval = JSON.parse(e.data)
        onApproval?.(data)
      } catch {
        // ignore
      }
    })

    // clarify event: agent asks a question
    eventSource.addEventListener('clarify', (e) => {
      try {
        const data: SSEClarify = JSON.parse(e.data)
        onClarify?.(data)
      } catch {
        // ignore
      }
    })

    // approval_timeout event: approval timed out
    eventSource.addEventListener('approval_timeout', (e) => {
      try {
        const data = JSON.parse(e.data)
        const id = typeof data === 'string' ? data : data.id
        if (id) onApprovalTimeout?.(id)
      } catch {
        // ignore
      }
    })

    // clarify_timeout event: clarification timed out
    eventSource.addEventListener('clarify_timeout', (e) => {
      try {
        const data = JSON.parse(e.data)
        onClarifyTimeout?.(typeof data === 'object' ? data : { id: data })
      } catch {
        // ignore
      }
    })

    // task event: task board update
    eventSource.addEventListener('task', (e) => {
      try {
        const data = JSON.parse(e.data)
        onTask?.(data)
      } catch {
        // ignore
      }
    })

    // delegation event: sub-agent delegation status
    eventSource.addEventListener('delegation', (e) => {
      try {
        const data = JSON.parse(e.data)
        onDelegation?.(data)
      } catch {
        // ignore
      }
    })

    // graph event: one structured execution-canvas frame (agent lifecycle,
    // tool call with args/result, sub-agent reasoning delta, transfer)
    eventSource.addEventListener('graph', (e) => {
      try {
        const data = JSON.parse(e.data)
        onGraph?.(data)
      } catch {
        // ignore
      }
    })

    // cron event: cron job status
    eventSource.addEventListener('cron', (e) => {
      try {
        const data = JSON.parse(e.data)
        onCron?.(data)
      } catch {
        // ignore
      }
    })

    // sidekick event: quiet advisory note (rendered as an inline chip, never
    // dispatched as a notification - decision Q3).
    eventSource.addEventListener('sidekick', (e) => {
      try {
        const note = parseSidekickEvent(e.data)
        if (note) sidekickNotes.value.push(note)
      } catch {
        // ignore parse errors
      }
    })
  }

  // addNote appends a locally-generated sidekick chip (usage hints, API
  // errors). Quiet by construction - no toast/notification path exists here.
  function addNote(severity: string, text: string) {
    sidekickNotes.value.push({
      id: `sidekick-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`,
      severity,
      text,
      timestamp: Date.now(),
    })
  }

  // askSidekick sends an explicit question to the sidekick endpoint. The
  // answer arrives asynchronously as a sidekick SSE event (rendered as a
  // chip); both turns are persisted server-side under kind "sidekick".
  async function askSidekick(question: string): Promise<boolean> {
    const sid = sessionId()
    if (!sid) return false
    const q = question.trim()
    if (!q) {
      addNote('info', 'Usage: /sidekick <question> - ask the sidekick model a direct question')
      return false
    }

    // The answer (or its error) arrives over SSE. The stream closes after a
    // run completes, so asking cold would drop the reply into the void -
    // publishBytes discards events when a session has no subscribers. Open
    // the stream before the POST, mirroring sendMessage.
    if (!eventSource || eventSource.readyState === EventSource.CLOSED) {
      connect(sid)
    }

    try {
      await apiFetch(`/sessions/${sid}/sidekick`, { method: 'POST', body: { question: q } })
    } catch (err) {
      const msg = err instanceof Error ? err.message : 'sidekick request failed'
      addNote('warning', `sidekick unavailable: ${msg}`)
      return false
    }

    // Immediate acknowledgment: the 202 returns instantly while the model
    // call takes seconds.
    addNote('info', 'sidekick is thinking...')
    return true
  }

  // pushSidekickNote lets view code surface persisted sidekick records when
  // reloading session history.
  function pushSidekickNote(note: SidekickNote) {
    sidekickNotes.value.push(note)
  }

  // stopRun cancels the in-flight agent turn (POST /sessions/{id}/stop,
  // the web mirror of /stop). The run unwinds through the driver's error
  // path, so done still arrives and the stream closes normally. A 404
  // (nothing running - the run just finished) stays silent; anything else
  // surfaces as a chip because the run may still be going and Stop looks
  // like it worked.
  async function stopRun() {
    const sid = sessionId()
    if (!sid) return
    try {
      await apiFetch(`/sessions/${sid}/stop`, { method: 'POST', body: {} })
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) return
      addNote('warning', `stop failed (${err instanceof Error ? err.message : 'request failed'}) - the run may still be going; try again`)
    }
  }

  function scheduleReconnect(sid: string) {
    if (reconnectTimer) {
      clearTimeout(reconnectTimer)
    }
    reconnectTimer = setTimeout(() => {
      reconnectTimer = null
      reconnectDelay = Math.min(reconnectDelay * 2, 30000)
      connect(sid)
    }, reconnectDelay)
  }

  async function sendMessage(
    content: string,
    attachments?: Array<{ name: string; path: string; mime: string; label: string; data?: string }>,
    thinkingLevel?: string,
  ) {
    const sid = sessionId()
    if (!sid || (!content.trim() && (!attachments || attachments.length === 0))) return

    // Build the attachments array for the request body.
    // Text files: include path so the backend can read them.
    // Images with data: include base64 data.
    const atts = attachments?.map((a) => ({
      name: a.name,
      path: a.path,
      mime: a.mime,
      label: a.label,
      ...(a.data ? { data: a.data } : {}),
    }))

    // Add user message to the list
    messages.value.push({
      id: `user-${Date.now()}`,
      role: 'user',
      content: content.trim(),
      thinking: '',
      timestamp: Date.now(),
      ...(atts && atts.length > 0 ? { attachments: atts } : {}),
    })

    try {
      await apiFetch(`/sessions/${sid}/messages`, {
        method: 'POST',
        body: {
          content: content.trim(),
          ...(atts && atts.length > 0 ? { attachments: atts } : {}),
          // Per-message effort override; omitted on the server default so the
          // backend's configured thinking_level applies. Empty means "no
          // override" - never send an empty string.
          ...(thinkingLevel ? { thinking_level: thinkingLevel } : {}),
        },
      })

      // Start SSE connection if not already connected
      if (!eventSource || eventSource.readyState === EventSource.CLOSED) {
        isStreaming.value = true
        connect(sid)
      }
    } catch (err) {
      lastError.value = err instanceof Error ? err.message : 'Failed to send message'
      // Streaming state is owned by the done event, not the POST: a failed
      // POST (e.g. 429 under the per-session cap) must not clear the
      // indicator while an earlier run is still in flight.
    }
  }

  function clearMessages() {
    messages.value = []
    sidekickNotes.value = []
  }

  // Event registration helpers
  function onApprovalEvent(handler: (data: SSEApproval) => void) {
    onApproval = handler
  }

  function onApprovalTimeoutEvent(handler: (id: string) => void) {
    onApprovalTimeout = handler
  }

  function onClarifyEvent(handler: (data: SSEClarify) => void) {
    onClarify = handler
  }

  function onClarifyTimeoutEvent(handler: (data: { id: string }) => void) {
    onClarifyTimeout = handler
  }

  function onLogEvent(handler: (line: string) => void) {
    onLog = handler
  }

  function onTaskEvent(handler: (data: Record<string, unknown>) => void) {
    onTask = handler
  }

  function onDelegationEvent(handler: (data: Record<string, unknown>) => void) {
    onDelegation = handler
  }

  function onGraphEvent(handler: (data: Record<string, unknown>) => void) {
    onGraph = handler
  }

  function onCronEvent(handler: (data: Record<string, unknown>) => void) {
    onCron = handler
  }

  // disconnect closes the active stream and prevents the reconnect logic
  // from resurrecting it. Used on unmount and when the view switches to a
  // different session (e.g. /new), so late events from the old stream are
  // discarded with it.
  function disconnect() {
    if (reconnectTimer) {
      clearTimeout(reconnectTimer)
      reconnectTimer = null
    }
    doneReceived = true
    if (eventSource) {
      eventSource.close()
      eventSource = null
    }
    isStreaming.value = false
    connected.value = false
  }

  onUnmounted(disconnect)

  return {
    messages,
    isStreaming: readonly(isStreaming),
    connected: readonly(connected),
    lastError: readonly(lastError),
    sidekickNotes: readonly(sidekickNotes),
    askSidekick,
    pushSidekickNote,
    sendMessage,
    stopRun,
    clearMessages,
    connect,
    disconnect,
    onApprovalEvent,
    onApprovalTimeoutEvent,
    onClarifyEvent,
    onClarifyTimeoutEvent,
    onLogEvent,
    onTaskEvent,
    onDelegationEvent,
    onGraphEvent,
    onCronEvent,
  }
}
