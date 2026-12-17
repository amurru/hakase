<script setup lang="ts">
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  addFallbackRow,
  convertFallbackRow,
  fallbackKeyReentryWarning,
  fallbackKeyStatus,
  moveFallbackRow,
  removeFallbackRow,
  FALLBACK_PROVIDER_NAMES,
  type FallbackChainRow,
  type FallbackKeyStatus,
} from '@/lib/fallbackProviders'
import { AlertCircle, ArrowDown, ArrowUp, KeyRound, Plus, Trash2 } from '@lucide/vue'

const props = defineProps<{
  rows: FallbackChainRow[]
  disabled?: boolean
}>()

const emit = defineEmits<{
  (e: 'update:rows', value: FallbackChainRow[]): void
}>()

function emitRows(next: FallbackChainRow[]) {
  emit('update:rows', next)
}

function updateRow(id: string, patch: Partial<FallbackChainRow>) {
  emitRows(props.rows.map((row) => (row.id === id ? { ...row, ...patch } : row)))
}

function onProviderChange(id: string, event: Event) {
  const target = event.target as HTMLSelectElement
  updateRow(id, { provider: target.value })
}

function onKeyInput(id: string, value: string | number) {
  // Typing a new key cancels a pending clear.
  updateRow(id, { api_key_input: String(value), clear_api_key: false })
}

function clearKey(id: string) {
  // Clearing a stored key blanks any draft; the flag is saved with the main
  // Settings Save button.
  updateRow(id, { clear_api_key: true, api_key_input: '' })
}

function undoClearKey(id: string) {
  updateRow(id, { clear_api_key: false })
}

function onAdd() {
  emitRows(addFallbackRow(props.rows))
}

function onRemove(id: string) {
  emitRows(removeFallbackRow(props.rows, id))
}

function onMove(id: string, direction: -1 | 1) {
  emitRows(moveFallbackRow(props.rows, id, direction))
}

function onConvert(id: string) {
  emitRows(convertFallbackRow(props.rows, id))
}

function fieldId(id: string, name: string): string {
  return `fallback-${id}-${name}`
}

function keyStatusLabel(status: FallbackKeyStatus): string {
  switch (status) {
    case 'will-clear':
      return 'will clear on save'
    case 'will-replace':
      return 'will replace on save'
    case 'stored':
      return 'key set'
    case 'none':
      return 'no key'
  }
}

function keyStatusClass(status: FallbackKeyStatus): string {
  switch (status) {
    case 'will-clear':
      return 'border-destructive/30 bg-destructive/10 text-destructive'
    case 'will-replace':
      return 'border-amber-500/30 bg-amber-500/10 text-amber-500'
    case 'stored':
      return 'border-emerald-500/30 bg-emerald-500/10 text-emerald-500'
    case 'none':
      return 'text-muted-foreground'
  }
}

function modelPlaceholder(row: FallbackChainRow): string {
  if (row.provider === 'openai-compatible') return 'e.g. llama3.3:70b'
  return 'provider default'
}

function baseURLPlaceholder(row: FallbackChainRow): string {
  if (row.provider === 'openai-compatible') return 'http://localhost:11434/v1'
  return 'provider default endpoint'
}
</script>

<template>
  <div class="grid gap-3">
    <div
      v-if="rows.length === 0"
      class="rounded-md border border-dashed border-border px-4 py-3 text-sm text-muted-foreground"
    >
      No fallback providers configured. The primary provider handles all requests.
    </div>

    <div
      v-for="(row, idx) in rows"
      :key="row.id"
      class="grid gap-3 rounded-md border border-border p-3"
    >
      <div class="flex items-center justify-between gap-2">
        <span class="text-xs font-medium text-muted-foreground">
          Fallback {{ idx + 1 }}
        </span>
        <div class="flex items-center gap-1">
          <Button
            type="button"
            variant="ghost"
            size="icon-xs"
            :disabled="disabled || idx === 0"
            :aria-label="`Move fallback ${idx + 1} up`"
            @click="onMove(row.id, -1)"
          >
            <ArrowUp class="h-3 w-3" />
          </Button>
          <Button
            type="button"
            variant="ghost"
            size="icon-xs"
            :disabled="disabled || idx === rows.length - 1"
            :aria-label="`Move fallback ${idx + 1} down`"
            @click="onMove(row.id, 1)"
          >
            <ArrowDown class="h-3 w-3" />
          </Button>
          <Button
            type="button"
            variant="ghost"
            size="icon-xs"
            class="text-destructive"
            :disabled="disabled"
            :aria-label="`Remove fallback ${idx + 1}`"
            @click="onRemove(row.id)"
          >
            <Trash2 class="h-3 w-3" />
          </Button>
        </div>
      </div>

      <div class="grid gap-2">
        <Label :for="fieldId(row.id, 'provider')" class="text-xs">Provider</Label>
        <select
          :id="fieldId(row.id, 'provider')"
          :value="row.provider"
          :disabled="disabled"
          :aria-label="`Fallback ${idx + 1} provider`"
          class="h-9 w-full rounded-md border border-input bg-transparent px-3 py-1 text-sm focus-visible:border-ring focus-visible:ring-ring/50 focus-visible:ring-3 disabled:pointer-events-none disabled:opacity-50"
          @change="onProviderChange(row.id, $event)"
        >
          <option value="">Select provider</option>
          <option v-for="name in FALLBACK_PROVIDER_NAMES" :key="name" :value="name">
            {{ name }}
          </option>
        </select>
      </div>

      <div v-if="row.legacy" class="flex flex-wrap items-start gap-2">
        <div class="grid gap-1">
          <div class="flex items-center gap-2">
            <Badge variant="outline" class="text-[10px] uppercase">legacy string</Badge>
            <span class="text-xs text-muted-foreground">
              Stays a provider-name string until customized; a keyless legacy entry only inherits the
              primary key when its provider matches.
            </span>
          </div>
        </div>
        <Button
          type="button"
          variant="outline"
          size="sm"
          class="h-7 px-2"
          :disabled="disabled"
          :aria-label="`Customize fallback ${idx + 1}`"
          @click="onConvert(row.id)"
        >
          Customize
        </Button>
      </div>

      <template v-else>
        <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <div class="grid gap-2">
            <Label :for="fieldId(row.id, 'model')" class="text-xs">Model name</Label>
            <Input
              :id="fieldId(row.id, 'model')"
              :model-value="row.model_name"
              :disabled="disabled"
              :placeholder="modelPlaceholder(row)"
              :aria-label="`Fallback ${idx + 1} model name`"
              class="h-8 text-sm"
              @update:model-value="(value) => updateRow(row.id, { model_name: String(value) })"
            />
          </div>
          <div class="grid gap-2">
            <Label :for="fieldId(row.id, 'base-url')" class="text-xs">Base URL</Label>
            <Input
              :id="fieldId(row.id, 'base-url')"
              :model-value="row.base_url"
              :disabled="disabled"
              :placeholder="baseURLPlaceholder(row)"
              :aria-label="`Fallback ${idx + 1} base URL`"
              class="h-8 text-sm"
              @update:model-value="(value) => updateRow(row.id, { base_url: String(value) })"
            />
          </div>
        </div>

        <div class="grid gap-2 rounded-md border border-border/70 bg-muted/20 p-3">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2">
              <KeyRound class="h-3.5 w-3.5 text-muted-foreground" />
              <span class="text-xs font-medium">API key</span>
              <Badge
                variant="outline"
                :class="keyStatusClass(fallbackKeyStatus(row))"
                class="text-[10px]"
              >
                {{ keyStatusLabel(fallbackKeyStatus(row)) }}
              </Badge>
            </div>
            <div class="flex items-center gap-1">
              <Button
                v-if="row.has_stored_key && !row.clear_api_key"
                type="button"
                variant="ghost"
                size="sm"
                class="h-7 px-2 text-destructive"
                :disabled="disabled"
                :aria-label="`Clear stored key for fallback ${idx + 1}`"
                @click="clearKey(row.id)"
              >
                Clear stored key
              </Button>
              <Button
                v-if="row.clear_api_key"
                type="button"
                variant="ghost"
                size="sm"
                class="h-7 px-2"
                :disabled="disabled"
                :aria-label="`Undo clear for fallback ${idx + 1}`"
                @click="undoClearKey(row.id)"
              >
                Undo clear
              </Button>
            </div>
          </div>

          <div class="grid gap-2">
            <Label :for="fieldId(row.id, 'api-key')" class="sr-only">API key</Label>
            <Input
              :id="fieldId(row.id, 'api-key')"
              :model-value="row.api_key_input"
              type="password"
              autocomplete="off"
              :disabled="disabled"
              :placeholder="
                row.has_stored_key
                  ? 'Paste a new key to replace the stored key (never displayed)'
                  : 'Paste an API key for this entry (never displayed)'
              "
              :aria-label="`Fallback ${idx + 1} API key`"
              class="h-8 text-sm"
              @update:model-value="(value) => onKeyInput(row.id, value)"
            />
          </div>

          <p class="text-[11px] text-muted-foreground">
            Stored keys are never returned or displayed. Key and chain changes here are saved with the
            main Settings Save button.
          </p>

          <div
            v-if="fallbackKeyReentryWarning(row)"
            class="flex items-start gap-2 rounded-md border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs text-amber-500"
          >
            <AlertCircle class="mt-0.5 h-3.5 w-3.5 shrink-0" />
            <span>{{ fallbackKeyReentryWarning(row) }}</span>
          </div>
        </div>
      </template>
    </div>

    <div>
      <Button type="button" variant="outline" size="sm" :disabled="disabled" @click="onAdd">
        <Plus class="mr-1 h-3.5 w-3.5" />
        Add fallback provider
      </Button>
    </div>
  </div>
</template>
