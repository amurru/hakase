<script setup lang="ts">
import { ref, computed, watch, onMounted, onUnmounted } from 'vue'
import { useRouter } from 'vue-router'
import { useSessionStore, type SessionSummary, type ProjectSummary } from '@/stores/session'
import { useAppStore } from '@/stores/app'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Badge } from '@/components/ui/badge'
import { ScrollArea } from '@/components/ui/scroll-area'
import EmptyState from '@/components/EmptyState.vue'
import ListSkeleton from '@/components/ListSkeleton.vue'

import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from '@/components/ui/dialog'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Plus, Search, MoreVertical, Archive, ArchiveRestore, Trash2, MessageSquare, Loader2, FolderOpen, GitBranch, Pencil, ChevronDown, ChevronRight, Pin, PinOff, RotateCw } from '@lucide/vue'

const router = useRouter()
const sessionStore = useSessionStore()
const appStore = useAppStore()

const searchQuery = ref('')
const createDialogOpen = ref(false)
const newSessionTitle = ref('')
const newProjectId = ref('')
const projects = ref<ProjectSummary[]>([])
const deleteTarget = ref<SessionSummary | null>(null)
const deleteDialogOpen = ref(false)
const creating = ref(false)
const deleting = ref(false)
const archivingId = ref<string | null>(null)
const restoringId = ref<string | null>(null)
const renameTarget = ref<SessionSummary | null>(null)
const renameDialogOpen = ref(false)
const renameTitle = ref('')
const renaming = ref(false)
const showArchived = ref(false)

// Pinned sessions (UX-08): local-only ordering aid, persisted per browser.
// Pinned rows sort first and carry a pin mark; the pin travels with the id,
// not the list position, so refreshes keep it.
const PINNED_KEY = 'hakase_pinned_sessions'
function readPinned(): string[] {
  try {
    const raw = JSON.parse(localStorage.getItem(PINNED_KEY) ?? '[]')
    return Array.isArray(raw) ? raw.filter((id): id is string => typeof id === 'string') : []
  } catch {
    return []
  }
}
const pinnedIds = ref<string[]>(readPinned())
function isPinned(session: SessionSummary): boolean {
  return pinnedIds.value.includes(session.id)
}
function togglePin(session: SessionSummary) {
  pinnedIds.value = isPinned(session)
    ? pinnedIds.value.filter((id) => id !== session.id)
    : [...pinnedIds.value, session.id]
  localStorage.setItem(PINNED_KEY, JSON.stringify(pinnedIds.value))
}

// List filters (UX-08): search text plus one cheap chip.
const filter = ref<'all' | 'pinned' | 'week'>('all')
const WEEK_MS = 7 * 24 * 60 * 60 * 1000

// Registered projects that are ready to be bound to a new session (DP-7).
const readyProjects = computed(() => projects.value.filter((p) => p.status === 'ready'))

// Refresh the project list when the create dialog opens so newly registered
// projects are selectable without a page reload.
watch(createDialogOpen, (open) => {
  if (open) {
    sessionStore.fetchProjects().then((list) => {
      projects.value = list
    })
  }
})

async function handleCreate() {
  const title = newSessionTitle.value.trim() || 'New Session'
  creating.value = true
  const created = await sessionStore.createSession(title, newProjectId.value || undefined)
  creating.value = false
  if (created) {
    newSessionTitle.value = ''
    newProjectId.value = ''
    createDialogOpen.value = false
    if (created.project_id) {
      // Jump straight into the bound session like handleSwitch does.
      appStore.setActiveSessionTitle(created.title)
      appStore.setActiveProjectName(created.project_name ?? '')
      router.push({ path: '/chat', query: { session: created.id } })
    }
  }
}

// Search runs on the server: GET /sessions?q= matches the title, the rolling
// description, and message content, so a session can be found by something
// said in it. Debounced so typing does not fire one request per keystroke.
let searchTimer: ReturnType<typeof setTimeout> | undefined
watch(searchQuery, (q) => {
  clearTimeout(searchTimer)
  searchTimer = setTimeout(() => {
    sessionStore.fetchSessions(q.trim())
  }, 250)
})

const filteredSessions = computed(() => {
  const now = Date.now()
  const list = sessionStore.sessions.filter((s) => {
    if (filter.value === 'pinned' && !isPinned(s)) return false
    if (filter.value === 'week' && now - new Date(s.updated_at).getTime() > WEEK_MS) return false
    return true
  })
  // Pinned rows sort first; everything else keeps server order.
  return [...list].sort((a, b) => Number(isPinned(b)) - Number(isPinned(a)))
})

const pinnedCount = computed(() => sessionStore.sessions.filter((s) => isPinned(s)).length)

const emptyResultTitle = computed(() => {
  if (searchQuery.value.trim()) return `No sessions match "${searchQuery.value.trim()}"`
  if (filter.value === 'pinned') return 'No pinned sessions'
  return 'No sessions this week'
})

function clearFilters() {
  searchQuery.value = ''
  filter.value = 'all'
}

function reload() {
  sessionStore.fetchSessions(searchQuery.value.trim())
  sessionStore.fetchArchivedSessions()
}

function relativeTime(dateStr: string): string {
  const now = Date.now()
  const then = new Date(dateStr).getTime()
  const diff = now - then
  const seconds = Math.floor(diff / 1000)
  if (seconds < 60) return 'just now'
  const minutes = Math.floor(seconds / 60)
  if (minutes < 60) return `${minutes}m ago`
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return `${hours}h ago`
  const days = Math.floor(hours / 24)
  if (days < 30) return `${days}d ago`
  return new Date(dateStr).toLocaleDateString()
}

function isActiveSession(session: SessionSummary): boolean {
  return sessionStore.activeSession?.active === true && sessionStore.activeSession?.session_id === session.id
}

async function handleSwitch(session: SessionSummary) {
  await sessionStore.switchSession(session.id)
  appStore.setActiveSessionTitle(session.title)
  appStore.setActiveProjectName(session.project_name ?? '')
  // ChatView reads ?session= on mount to load history and attach the SSE stream.
  router.push({ path: '/chat', query: { session: session.id } })
}

async function handleArchive(session: SessionSummary) {
  archivingId.value = session.id
  await sessionStore.archiveSession(session.id)
  archivingId.value = null
}

function openRename(session: SessionSummary) {
  renameTarget.value = session
  renameTitle.value = session.title
  renameDialogOpen.value = true
}

async function handleRename() {
  const target = renameTarget.value
  const title = renameTitle.value.trim()
  if (!target || !title) return
  renaming.value = true
  const ok = await sessionStore.renameSession(target.id, title)
  renaming.value = false
  if (ok) {
    // Keep the status-bar title in sync when the active session is renamed.
    if (isActiveSession(target)) {
      appStore.setActiveSessionTitle(title)
    }
    renameTarget.value = null
    renameDialogOpen.value = false
  }
}

async function handleRestore(session: SessionSummary) {
  restoringId.value = session.id
  await sessionStore.unarchiveSession(session.id)
  restoringId.value = null
}

function confirmDelete(session: SessionSummary) {
  deleteTarget.value = session
  deleteDialogOpen.value = true
}

async function handleDelete() {
  if (!deleteTarget.value) return
  deleting.value = true
  await sessionStore.deleteSession(deleteTarget.value.id)
  deleting.value = false
  deleteTarget.value = null
  deleteDialogOpen.value = false
}

onMounted(() => {
  // The store outlives this page: start unfiltered so the visible (empty)
  // search input always matches the list.
  sessionStore.fetchSessions('')
  sessionStore.fetchArchivedSessions()
  sessionStore.fetchActiveSession()
})

onUnmounted(() => {
  clearTimeout(searchTimer)
})
</script>

<template>
  <div class="flex h-full flex-col">
    <!-- Header -->
    <div class="flex shrink-0 items-center justify-between border-b border-border px-6 py-4">
      <div class="flex items-center gap-3">
        <h1 class="text-lg font-semibold">Sessions</h1>
        <Badge variant="secondary" class="tabular-nums">
          {{ sessionStore.sessions.length }}
        </Badge>
      </div>

      <Dialog v-model:open="createDialogOpen">
        <DialogTrigger as-child>
          <Button size="sm" class="gap-2">
            <Plus class="h-4 w-4" />
            New Session
          </Button>
        </DialogTrigger>
        <DialogContent class="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>Create New Session</DialogTitle>
            <DialogDescription>
              Give your session a name to easily find it later.
            </DialogDescription>
          </DialogHeader>
          <div class="py-4 space-y-3">
            <Input
              v-model="newSessionTitle"
              placeholder="Session title (optional)"
              autofocus
              @keydown.enter="handleCreate"
            />
            <div>
              <label
                for="new-session-project"
                class="mb-1 block text-xs font-medium text-muted-foreground"
              >
                Registered project (optional)
              </label>
              <select
                id="new-session-project"
                v-model="newProjectId"
                class="h-9 w-full rounded-md border border-input bg-transparent px-3 py-1 text-sm focus-visible:border-ring focus-visible:ring-ring/50 focus-visible:ring-3"
              >
                <option value="">
                  No project (local session)
                </option>
                <option
                  v-for="p in readyProjects"
                  :key="p.id"
                  :value="p.id"
                >
                  {{ p.name }}
                </option>
              </select>
              <p
                v-if="readyProjects.length === 0"
                class="mt-1 text-xs text-muted-foreground"
              >
                No ready projects on this server yet. Sessions bound to a
                project work against its managed checkout (remote-web mode).
              </p>
            </div>
          </div>
          <DialogFooter>
            <Button variant="outline" @click="createDialogOpen = false">
              Cancel
            </Button>
            <Button :disabled="creating" @click="handleCreate">
              <Loader2 v-if="creating" class="mr-2 h-4 w-4 animate-spin" />
              Create
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>

    <!-- Search + filters -->
    <div class="shrink-0 space-y-2 border-b border-border px-6 py-3">
      <div class="relative">
        <Search class="absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-muted-foreground" />
        <Input
          v-model="searchQuery"
          placeholder="Search sessions..."
          class="pl-9"
        />
      </div>
      <div class="flex items-center gap-1.5" role="group" aria-label="Session filters">
        <Button
          size="sm"
          :variant="filter === 'all' ? 'secondary' : 'ghost'"
          class="h-7 px-2.5 text-xs"
          @click="filter = 'all'"
        >
          All
        </Button>
        <Button
          size="sm"
          :variant="filter === 'pinned' ? 'secondary' : 'ghost'"
          class="h-7 gap-1 px-2.5 text-xs"
          @click="filter = 'pinned'"
        >
          <Pin class="h-3 w-3" />
          Pinned
          <span class="tabular-nums text-muted-foreground">{{ pinnedCount }}</span>
        </Button>
        <Button
          size="sm"
          :variant="filter === 'week' ? 'secondary' : 'ghost'"
          class="h-7 px-2.5 text-xs"
          @click="filter = 'week'"
        >
          This week
        </Button>
      </div>
      <!-- Load error with retry (UX-09); the previous list stays in place -->
      <div
        v-if="sessionStore.loadError"
        role="alert"
        class="flex items-center gap-2 rounded-md border border-destructive/30 bg-destructive/10 px-3 py-2 text-xs text-destructive"
      >
        <span class="min-w-0 flex-1 truncate">{{ sessionStore.loadError }}</span>
        <Button
          variant="ghost"
          size="sm"
          class="h-6 shrink-0 gap-1 px-2 text-xs text-destructive hover:text-destructive"
          @click="reload"
        >
          <RotateCw class="h-3 w-3" />
          Retry
        </Button>
      </div>
    </div>

    <!-- Session list -->
    <ScrollArea class="flex-1">
      <!-- Loading skeletons (UX-08/09): shape of the rows, no spinner flash.
           A refresh with rows in place keeps the list instead. -->
      <ListSkeleton
        v-if="sessionStore.loading && sessionStore.sessions.length === 0"
        :rows="6"
      />

      <template v-else>
        <!-- Empty state -->
        <EmptyState
          v-if="filteredSessions.length === 0 && !searchQuery.trim() && filter === 'all'"
          title="No sessions yet"
          description="Sessions keep your conversations organized. Create one to get started."
        >
          <template #icon>
            <FolderOpen class="h-10 w-10" />
          </template>
          <template #action>
            <Button variant="outline" size="sm" @click="createDialogOpen = true">
              <Plus class="mr-2 h-4 w-4" />
              Create your first session
            </Button>
          </template>
        </EmptyState>

        <!-- No search/filter results -->
        <EmptyState
          v-else-if="filteredSessions.length === 0"
          :title="emptyResultTitle"
          description="Try a different search term or filter."
        >
          <template #icon>
            <Search class="h-8 w-8" />
          </template>
          <template #action>
            <Button variant="outline" size="sm" @click="clearFilters">
              Clear search and filters
            </Button>
          </template>
        </EmptyState>

        <!-- Session items -->
        <div v-else class="divide-y divide-border">
          <div
            v-for="session in filteredSessions"
            :key="session.id"
            class="group flex items-center gap-4 px-6 py-3 transition-colors hover:bg-accent/50 cursor-pointer"
            @click="handleSwitch(session)"
          >
            <!-- Active indicator -->
            <div class="relative h-2 w-2 shrink-0">
              <span
                v-if="isActiveSession(session)"
                class="absolute inline-flex h-full w-full rounded-full bg-emerald-500"
              />
            </div>

            <!-- Content -->
            <div class="min-w-0 flex-1">
              <div class="flex items-center gap-2">
                <Pin
                  v-if="isPinned(session)"
                  class="h-3 w-3 shrink-0 text-muted-foreground"
                  aria-label="Pinned"
                />
                <p class="truncate text-sm font-medium">{{ session.title }}</p>
                <Badge
                  v-if="isActiveSession(session)"
                  variant="default"
                  class="shrink-0 bg-emerald-500/20 text-emerald-400 border-emerald-500/30"
                >
                  Active
                </Badge>
              </div>
              <p
                v-if="session.description"
                class="mt-0.5 truncate text-xs text-muted-foreground/80"
              >
                {{ session.description }}
              </p>
              <div class="mt-1 flex items-center gap-3 text-xs text-muted-foreground">
                <span
                  v-if="session.project_name"
                  class="flex items-center gap-1"
                  :title="`Bound to registered project ${session.project_name}`"
                >
                  <GitBranch class="h-3 w-3" />
                  {{ session.project_name }}
                </span>
                <span>{{ relativeTime(session.updated_at) }}</span>
                <span class="flex items-center gap-1">
                  <MessageSquare class="h-3 w-3" />
                  {{ session.message_count }}
                </span>
              </div>
            </div>

            <!-- Dropdown menu -->
            <DropdownMenu @click.stop>
              <DropdownMenuTrigger as-child>
                <Button
                  variant="ghost"
                  size="icon-xs"
                  class="opacity-0 transition-opacity group-hover:opacity-100 group-focus-within:opacity-100 focus-visible:opacity-100 pointer-coarse:opacity-100"
                  @click.stop
                >
                  <MoreVertical class="h-4 w-4" />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                <DropdownMenuItem @click="togglePin(session)">
                  <PinOff v-if="isPinned(session)" class="mr-2 h-4 w-4" />
                  <Pin v-else class="mr-2 h-4 w-4" />
                  {{ isPinned(session) ? 'Unpin' : 'Pin to top' }}
                </DropdownMenuItem>
                <DropdownMenuItem @click="openRename(session)">
                  <Pencil class="mr-2 h-4 w-4" />
                  Rename
                </DropdownMenuItem>
                <DropdownMenuItem
                  :disabled="archivingId === session.id"
                  @click="handleArchive(session)"
                >
                  <Archive class="mr-2 h-4 w-4" />
                  Archive
                </DropdownMenuItem>
                <DropdownMenuSeparator />
                <DropdownMenuItem
                  class="text-destructive focus:text-destructive"
                  @click="confirmDelete(session)"
                >
                  <Trash2 class="mr-2 h-4 w-4" />
                  Delete
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </div>
        </div>

        <!-- Archived sessions (collapsible, below the active list) -->
        <div v-if="sessionStore.archivedSessions.length > 0" class="border-t border-border">
          <button
            class="flex w-full items-center gap-2 px-6 py-3 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground"
            @click="showArchived = !showArchived"
          >
            <ChevronDown v-if="showArchived" class="h-3.5 w-3.5" />
            <ChevronRight v-else class="h-3.5 w-3.5" />
            Archived
            <Badge variant="secondary" class="ml-auto tabular-nums">
              {{ sessionStore.archivedSessions.length }}
            </Badge>
          </button>
          <div v-if="showArchived" class="divide-y divide-border">
            <div
              v-for="session in sessionStore.archivedSessions"
              :key="session.id"
              class="group flex items-center gap-4 px-6 py-3 opacity-70 transition-colors hover:bg-accent/50 hover:opacity-100"
            >
              <Archive class="h-3.5 w-3.5 shrink-0 text-muted-foreground" />

              <!-- Content -->
              <div class="min-w-0 flex-1">
                <p class="truncate text-sm">{{ session.title }}</p>
                <div class="mt-1 flex items-center gap-3 text-xs text-muted-foreground">
                  <span
                    v-if="session.project_name"
                    class="flex items-center gap-1"
                    :title="`Bound to registered project ${session.project_name}`"
                  >
                    <GitBranch class="h-3 w-3" />
                    {{ session.project_name }}
                  </span>
                  <span>{{ relativeTime(session.updated_at) }}</span>
                  <span class="flex items-center gap-1">
                    <MessageSquare class="h-3 w-3" />
                    {{ session.message_count }}
                  </span>
                </div>
              </div>

              <!-- Dropdown menu -->
              <DropdownMenu @click.stop>
                <DropdownMenuTrigger as-child>
                  <Button
                    variant="ghost"
                    size="icon-xs"
                    class="opacity-0 transition-opacity group-hover:opacity-100 group-focus-within:opacity-100 focus-visible:opacity-100 pointer-coarse:opacity-100"
                    @click.stop
                  >
                    <MoreVertical class="h-4 w-4" />
                  </Button>
                </DropdownMenuTrigger>
                <DropdownMenuContent align="end">
                  <DropdownMenuItem
                    :disabled="restoringId === session.id"
                    @click="handleRestore(session)"
                  >
                    <ArchiveRestore class="mr-2 h-4 w-4" />
                    Restore
                  </DropdownMenuItem>
                  <DropdownMenuSeparator />
                  <DropdownMenuItem
                    class="text-destructive focus:text-destructive"
                    @click="confirmDelete(session)"
                  >
                    <Trash2 class="mr-2 h-4 w-4" />
                    Delete
                  </DropdownMenuItem>
                </DropdownMenuContent>
              </DropdownMenu>
            </div>
          </div>
        </div>
      </template>
    </ScrollArea>

    <!-- Delete confirmation dialog -->
    <Dialog v-model:open="deleteDialogOpen">
      <DialogContent class="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Delete Session?</DialogTitle>
          <DialogDescription>
            This will permanently delete
            <span class="font-medium text-foreground">"{{ deleteTarget?.title }}"</span>
            and all its messages. This cannot be undone.
          </DialogDescription>
        </DialogHeader>
        <DialogFooter>
          <Button variant="outline" @click="deleteDialogOpen = false">
            Cancel
          </Button>
          <Button
            variant="destructive"
            :disabled="deleting"
            @click="handleDelete"
          >
            <Loader2 v-if="deleting" class="mr-2 h-4 w-4 animate-spin" />
            Delete
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>

    <!-- Rename dialog -->
    <Dialog v-model:open="renameDialogOpen">
      <DialogContent class="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Rename Session</DialogTitle>
          <DialogDescription>
            Choose a new name for
            <span class="font-medium text-foreground">"{{ renameTarget?.title }}"</span>.
          </DialogDescription>
        </DialogHeader>
        <div class="py-4">
          <Input
            v-model="renameTitle"
            placeholder="Session title"
            autofocus
            @keydown.enter="handleRename"
          />
        </div>
        <DialogFooter>
          <Button variant="outline" @click="renameDialogOpen = false">
            Cancel
          </Button>
          <Button
            :disabled="renaming || !renameTitle.trim()"
            @click="handleRename"
          >
            <Loader2 v-if="renaming" class="mr-2 h-4 w-4 animate-spin" />
            Rename
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  </div>
</template>
