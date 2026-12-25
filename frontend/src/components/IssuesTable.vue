<template>
  <div class="bg-surface rounded-xl border border-edge shadow-sm overflow-x-auto">
    <table class="min-w-full">
      <thead>
        <tr class="border-b border-edge-light">
          <th
            class="px-4 py-3 text-left text-[11px] font-semibold text-fg-subtle uppercase tracking-wider whitespace-nowrap"
            :class="sortable ? 'cursor-pointer select-none hover:text-fg-secondary transition-colors' : ''"
            @click="sortable && toggleSort('severity')"
          >Severity {{ sortable ? sortIcon('severity') : '' }}</th>
          <th class="px-4 py-3 text-left text-[11px] font-semibold text-fg-subtle uppercase tracking-wider">Title</th>
          <th
            class="px-4 py-3 text-left text-[11px] font-semibold text-fg-subtle uppercase tracking-wider hidden md:table-cell whitespace-nowrap"
            :class="sortable ? 'cursor-pointer select-none hover:text-fg-secondary transition-colors' : ''"
            @click="sortable && toggleSort('file')"
          >File {{ sortable ? sortIcon('file') : '' }}</th>
          <th
            class="px-4 py-3 text-left text-[11px] font-semibold text-fg-subtle uppercase tracking-wider whitespace-nowrap"
            :class="sortable ? 'cursor-pointer select-none hover:text-fg-secondary transition-colors' : ''"
            @click="sortable && toggleSort('issueType')"
          >Type {{ sortable ? sortIcon('issueType') : '' }}</th>
          <th v-if="showReviewType" class="px-4 py-3 text-left text-[11px] font-semibold text-fg-subtle uppercase tracking-wider">RT</th>
          <th class="px-4 py-3 text-left text-[11px] font-semibold text-fg-subtle uppercase tracking-wider hidden sm:table-cell md:min-w-[180px]">Feedback</th>
        </tr>
      </thead>
      <tbody>
        <template v-for="issue in displayIssues" :key="issue.issueId">
          <tr
            :id="'issue-' + issue.issueId"
            class="border-b border-edge-light hover:bg-accent-light/30 cursor-pointer transition-colors row-hover"
            :class="expandedId === issue.issueId ? 'bg-accent-light/40' : ''"
            @click="onToggle(issue.issueId)"
          >
            <td class="px-4 py-3">
              <SeverityBadge :severity="issue.severity" />
            </td>
            <td class="px-4 py-3 text-sm text-fg">
              <span class="inline-flex items-center gap-1.5 max-w-[150px] sm:max-w-xs" :class="titleClass" :title="issue.title">
                <span v-if="showLocalId && issue.localId" class="shrink-0 text-xs font-mono font-semibold text-fg-subtle">{{ issue.localId }}</span>
                <span v-html="linkifyTaskIds(issue.title, taskTrackerURL)" />
              </span>
            </td>
            <td class="px-4 py-3 hidden md:table-cell max-w-[200px] lg:max-w-xs" @click.stop>
              <div class="text-xs font-mono text-fg-muted truncate" :title="issue.file + (issue.lines ? ':' + issue.lines : '')">
                <a
                  v-if="project?.vcsURL && issue.commitHash"
                  :href="buildVcsFileURL(project.vcsURL, issue.commitHash, issue.file, issue.lines)"
                  target="_blank"
                  class="text-accent hover:text-accent-hover hover:underline"
                >{{ issue.file }}<span v-if="issue.lines" class="text-fg-subtle">:{{ issue.lines }}</span></a>
                <template v-else>{{ issue.file }}<span v-if="issue.lines" class="text-fg-faint">:{{ issue.lines }}</span></template>
              </div>
            </td>
            <td class="px-4 py-3 text-xs text-fg-muted">{{ issue.issueType }}</td>
            <td v-if="showReviewType" class="px-4 py-3">
              <InfoBadge>{{ reviewTypeLabel(issue.reviewType) }}</InfoBadge>
            </td>
            <td class="px-4 py-3 hidden sm:table-cell" @click.stop>
              <div class="flex flex-col gap-1.5">
                <div class="flex items-center gap-1">
                  <FeedbackButtons
                    :status-id="issue.statusId"
                    @feedback="onFeedback(issue, $event)"
                  />
                  <button
                    v-if="showCopyLink"
                    class="px-1.5 py-1 text-xs rounded-md border border-edge text-fg-faint hover:text-fg-muted hover:border-edge-strong transition-all fb-btn ml-1"
                    :title="copiedIssueId === issue.issueId ? 'Copied!' : 'Copy link'"
                    @click="$emit('copyLink', issue.issueId)"
                  >
                    <svg v-if="copiedIssueId !== issue.issueId" class="w-3.5 h-3.5" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M13.828 10.172a4 4 0 00-5.656 0l-4 4a4 4 0 105.656 5.656l1.102-1.101m-.758-4.899a4 4 0 005.656 0l4-4a4 4 0 00-5.656-5.656l-1.1 1.1"/></svg>
                    <svg v-else class="w-3.5 h-3.5 text-emerald-500" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M5 13l4 4L19 7"/></svg>
                  </button>
                </div>
                <!-- Inline comment -->
                <div v-if="inlineCommentId === issue.issueId" class="flex items-center gap-1">
                  <input
                    ref="inlineInput"
                    v-model="commentTexts[issue.issueId]"
                    type="text"
                    maxlength="255"
                    :placeholder="pendingFalsePositiveId === issue.issueId ? 'Why is it a false positive? (required)' : 'Comment...'"
                    class="w-full min-w-[120px] px-2 py-1 text-xs rounded-md border border-edge bg-surface text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent"
                    @keydown.enter="saveInlineComment(issue)"
                    @keydown.escape="closeInlineComment()"
                  />
                  <button
                    class="p-1 text-fg-subtle hover:text-accent transition-colors shrink-0"
                    :disabled="commentSaving[issue.issueId]"
                    @click="saveInlineComment(issue)"
                  ><svg class="w-3.5 h-3.5" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M5 13l4 4L19 7"/></svg></button>
                </div>
                <span v-if="inlineCommentId === issue.issueId && commentErrors[issue.issueId]" class="text-xs text-danger">{{ commentErrors[issue.issueId] }}</span>
              </div>
            </td>
          </tr>
          <!-- Expanded detail row -->
          <tr v-if="expandedId === issue.issueId" class="bg-surface-alt/60">
            <td :colspan="colspan" class="px-0 py-0">
              <div class="px-6 py-5 border-t border-edge-light space-y-3">
                <div class="flex flex-wrap items-center gap-2 text-xs text-fg-muted">
                  <span v-if="showLocalId && issue.localId" class="font-mono font-semibold text-fg-secondary">{{ issue.localId }}</span>
                  <InfoBadge>{{ issue.issueType }}</InfoBadge>
                  <InfoBadge>{{ reviewTypeLabel(issue.reviewType) }}</InfoBadge>
                  <span class="font-mono">
                    <a
                      v-if="project?.vcsURL && issue.commitHash"
                      :href="buildVcsFileURL(project.vcsURL, issue.commitHash, issue.file, issue.lines)"
                      target="_blank"
                      class="text-accent hover:text-accent-hover hover:underline"
                    >{{ issue.file }}<span v-if="issue.lines" class="text-fg-subtle">:{{ issue.lines }}</span></a>
                    <template v-else>{{ issue.file }}<span v-if="issue.lines">:{{ issue.lines }}</span></template>
                  </span>
                  <ProvenanceBadge :sources="issue.sources" />
                </div>
                <!-- Comment (moved up) -->
                <div class="flex flex-col sm:flex-row gap-2 pt-2 border-t border-edge-light" @click.stop>
                  <PTextarea
                    v-model="commentTexts[issue.issueId]"
                    :placeholder="pendingFalsePositiveId === issue.issueId ? 'Why is it a false positive? (required)' : 'Add comment...'"
                    maxlength="255"
                  />
                  <div class="flex items-start gap-2">
                    <button
                      class="px-3 py-1.5 text-sm font-medium rounded-lg transition-colors disabled:opacity-50"
                      :class="isCommentDirty(issue.issueId)
                        ? 'text-white bg-accent hover:bg-accent-hover'
                        : 'text-fg-subtle bg-edge-light cursor-default'"
                      :disabled="commentSaving[issue.issueId] || !isCommentDirty(issue.issueId)"
                      @click="saveComment(issue)"
                    >{{ commentSaving[issue.issueId] ? 'Saving...' : 'Save' }}</button>
                    <span v-if="commentErrors[issue.issueId]" class="text-xs text-danger py-2">{{ commentErrors[issue.issueId] }}</span>
                  </div>
                </div>
                <p v-if="issue.description" class="text-sm text-fg-secondary leading-relaxed" v-html="linkifyTaskIds(issue.description, taskTrackerURL)" />
                <MarkdownContent v-if="issue.content" :content="issue.content" :task-tracker-url="taskTrackerURL" />
                <!-- Suggested Fix -->
                <details v-if="issue.suggestedFix" class="mt-3 border border-edge rounded-lg overflow-hidden">
                  <summary class="px-3 py-2 text-xs font-medium text-fg-subtle bg-surface-alt cursor-pointer hover:text-fg-secondary transition-colors select-none">
                    Suggested Fix
                  </summary>
                  <div class="px-3 py-2">
                    <MarkdownContent :content="issue.suggestedFix" />
                  </div>
                </details>
                <!-- Feedback (mobile) -->
                <div class="sm:hidden flex items-center gap-2 pt-2 border-t border-edge-light" @click.stop>
                  <span class="text-xs text-fg-subtle">Feedback</span>
                  <FeedbackButtons
                    :status-id="issue.statusId"
                    @feedback="onFeedback(issue, $event)"
                  />
                </div>
              </div>
            </td>
          </tr>
        </template>
        <tr v-if="displayIssues.length === 0">
          <td :colspan="colspan" class="px-4 py-12 text-center text-sm text-fg-subtle">{{ emptyText }}</td>
        </tr>
      </tbody>
    </table>
  </div>
</template>

<script setup lang="ts">
import { ref, reactive, computed, watch, nextTick } from 'vue'
import api, { type Issue, type Project } from '../api/factory'
import { ApiRpcError } from '../api/errors'
import SeverityBadge from './SeverityBadge.vue'
import MarkdownContent from './MarkdownContent.vue'
import PTextarea from './PTextarea.vue'
import InfoBadge from './InfoBadge.vue'
import ProvenanceBadge from './ProvenanceBadge.vue'
import FeedbackButtons from './FeedbackButtons.vue'
import { StatusFalsePositive } from '../constants/status'
import { useFormat } from '../composables/useFormat'
import { linkifyTaskIds } from '../composables/useTaskLink'

const { reviewTypeLabel, buildVcsFileURL, compareSeverity } = useFormat()
const taskTrackerURL = computed(() => props.project?.taskTrackerURL ?? null)

const props = withDefaults(defineProps<{
  issues: Issue[]
  project: Project | null
  sortable?: boolean
  showReviewType?: boolean
  showLocalId?: boolean
  showCopyLink?: boolean
  copiedIssueId?: number | null
  titleClass?: string
  emptyText?: string
  expandedId?: number | null
}>(), {
  sortable: false,
  showReviewType: false,
  showLocalId: true,
  showCopyLink: false,
  copiedIssueId: null,
  titleClass: 'line-clamp-1',
  emptyText: 'No issues found.',
  expandedId: null,
})

const emit = defineEmits<{
  feedback: [issue: Issue, statusId: number]
  copyLink: [issueId: number]
  'update:expandedId': [id: number | null]
}>()

// Sorting (active only when sortable)
const sortField = ref<'severity' | 'file' | 'issueType'>('severity')
const sortAsc = ref(true)

function toggleSort(field: 'severity' | 'file' | 'issueType') {
  if (sortField.value === field) {
    sortAsc.value = !sortAsc.value
  } else {
    sortField.value = field
    sortAsc.value = true
  }
}

function sortIcon(field: string): string {
  if (sortField.value !== field) return ''
  return sortAsc.value ? '\u25B2' : '\u25BC'
}

const displayIssues = computed(() => {
  if (!props.sortable) return props.issues
  const copy = [...props.issues]
  copy.sort((a, b) => {
    let cmp = 0
    if (sortField.value === 'severity') cmp = compareSeverity(a.severity, b.severity)
    else if (sortField.value === 'file') cmp = a.file.localeCompare(b.file)
    else if (sortField.value === 'issueType') cmp = a.issueType.localeCompare(b.issueType)
    return sortAsc.value ? cmp : -cmp
  })
  return copy
})

const colspan = computed(() => {
  let cols = 5 // severity, title, file, type, feedback
  if (props.showReviewType) cols++
  return cols
})

// Comments (encapsulated)
const commentTexts = reactive<Record<number, string>>({})
const commentOriginals = reactive<Record<number, string>>({})
const commentSaving = reactive<Record<number, boolean>>({})
const commentErrors = reactive<Record<number, string>>({})

function isCommentDirty(issueId: number): boolean {
  return (commentTexts[issueId] ?? '') !== (commentOriginals[issueId] ?? '')
}

// saveComment persists the comment and returns whether it was saved. A false
// positive waiting for its reason is applied once a non-empty comment lands.
async function saveComment(issue: Issue): Promise<boolean> {
  const id = issue.issueId
  const text = commentTexts[id]?.trim() || ''
  commentErrors[id] = ''
  if (pendingFalsePositiveId.value === id && !text) {
    commentErrors[id] = 'A reason is required to mark a false positive'
    return false
  }
  commentSaving[id] = true
  try {
    await api.review.setComment({ issueId: id, comment: text || undefined })
    issue.comment = text || undefined
    commentOriginals[id] = commentTexts[id] ?? ''
    if (pendingFalsePositiveId.value === id) {
      pendingFalsePositiveId.value = null
      emit('feedback', issue, StatusFalsePositive)
    }
    return true
  } catch (e) {
    commentErrors[id] = e instanceof ApiRpcError ? e.message : 'Failed to save comment'
    return false
  } finally {
    commentSaving[id] = false
  }
}

function initializeComment(id: number) {
  const issue = props.issues.find(i => i.issueId === id)
  if (issue) {
    commentTexts[id] = issue.comment ?? ''
    commentOriginals[id] = issue.comment ?? ''
  }
}

// Inline comment in Feedback cell
const inlineCommentId = ref<number | null>(null)
const inlineInput = ref<HTMLInputElement | null>(null)

// A false positive needs a reason: without it the instructions generator cannot
// tell a reviewer mistake from an accepted risk or a stray click. Marking an
// issue without a comment as a false positive waits here until a comment is saved.
const pendingFalsePositiveId = ref<number | null>(null)

function openInlineComment(issue: Issue) {
  if (!(issue.issueId in commentTexts)) {
    initializeComment(issue.issueId)
  }
  inlineCommentId.value = issue.issueId
  nextTick(() => inlineInput.value?.focus())
}

function onFeedback(issue: Issue, statusId: number) {
  pendingFalsePositiveId.value = null
  if (statusId === StatusFalsePositive && !issue.comment?.trim()) {
    pendingFalsePositiveId.value = issue.issueId
    openInlineComment(issue)
    return
  }
  emit('feedback', issue, statusId)
  if (statusId === StatusFalsePositive) {
    openInlineComment(issue)
  } else if (inlineCommentId.value === issue.issueId) {
    inlineCommentId.value = null
  }
}

async function saveInlineComment(issue: Issue) {
  if (await saveComment(issue)) {
    inlineCommentId.value = null
  }
}

function closeInlineComment() {
  inlineCommentId.value = null
  pendingFalsePositiveId.value = null
}

function onToggle(id: number) {
  inlineCommentId.value = null
  if (props.expandedId === id) {
    emit('update:expandedId', null)
  } else {
    emit('update:expandedId', id)
    if (!(id in commentTexts)) {
      initializeComment(id)
    }
  }
}

// Инициализировать комментарий при изменении expandedId извне (например, при навигации по хешу)
watch(() => props.expandedId, (newId) => {
  if (newId !== null && !(newId in commentTexts)) {
    initializeComment(newId)
  }
}, { immediate: true })
</script>
