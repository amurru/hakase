package agent

import (
	"time"

	"amurru/hakase/internal/util"
)

// Task management types - extracted from agent.go so both the TUI task pane
// and web task board can import them without pulling in the full agent package.

type TaskStatus string

const (
	TaskStatusPending    TaskStatus = "pending"
	TaskStatusInProgress TaskStatus = "in_progress"
	TaskStatusCompleted  TaskStatus = "completed"
	TaskStatusFailed     TaskStatus = "failed"
	TaskStatusCancelled  TaskStatus = "cancelled"
	TaskStatusSkipped    TaskStatus = "skipped"
	TaskStatusBlocked    TaskStatus = "blocked"
	TaskStatusArchived   TaskStatus = "archived"
)

var ValidTransitions = map[TaskStatus][]TaskStatus{
	TaskStatusPending:    {TaskStatusInProgress, TaskStatusCompleted, TaskStatusFailed, TaskStatusCancelled, TaskStatusSkipped},
	TaskStatusInProgress: {TaskStatusCompleted, TaskStatusFailed, TaskStatusCancelled, TaskStatusBlocked},
	TaskStatusBlocked:    {TaskStatusInProgress, TaskStatusCancelled},
	TaskStatusCompleted:  {TaskStatusArchived},
	TaskStatusFailed:     {},
	TaskStatusCancelled:  {},
	TaskStatusSkipped:    {},
	TaskStatusArchived:   {},
}

// taskStatusOrder is the canonical list of allowed task statuses, used for
// validation and documented in the task tool schemas.
var taskStatusOrder = []TaskStatus{
	TaskStatusPending,
	TaskStatusInProgress,
	TaskStatusCompleted,
	TaskStatusFailed,
	TaskStatusCancelled,
	TaskStatusSkipped,
	TaskStatusBlocked,
	TaskStatusArchived,
}

// TaskStatusValues returns every allowed task status as a string, in canonical
// order.
func TaskStatusValues() []string {
	out := make([]string, len(taskStatusOrder))
	for i, s := range taskStatusOrder {
		out[i] = string(s)
	}
	return out
}

// IsValidTaskStatus reports whether s is one of the defined TaskStatus values.
func IsValidTaskStatus(s TaskStatus) bool {
	for _, allowed := range taskStatusOrder {
		if s == allowed {
			return true
		}
	}
	return false
}

type TaskPriority string

const (
	TaskPriorityCritical TaskPriority = "critical"
	TaskPriorityHigh     TaskPriority = "high"
	TaskPriorityMedium   TaskPriority = "medium"
	TaskPriorityLow      TaskPriority = "low"
)

// taskPriorityOrder is the canonical list of allowed task priorities, used for
// validation and documented in the task tool schemas.
var taskPriorityOrder = []TaskPriority{
	TaskPriorityCritical,
	TaskPriorityHigh,
	TaskPriorityMedium,
	TaskPriorityLow,
}

// TaskPriorityValues returns every allowed task priority as a string, in
// canonical order.
func TaskPriorityValues() []string {
	out := make([]string, len(taskPriorityOrder))
	for i, p := range taskPriorityOrder {
		out[i] = string(p)
	}
	return out
}

// IsValidTaskPriority reports whether p is one of the defined TaskPriority
// values.
func IsValidTaskPriority(p TaskPriority) bool {
	for _, allowed := range taskPriorityOrder {
		if p == allowed {
			return true
		}
	}
	return false
}

type TaskMeta struct {
	ID           string         `json:"id"`
	Version      int            `json:"version"`
	Title        string         `json:"title"`
	Description  string         `json:"description,omitempty"`
	Status       TaskStatus     `json:"status"`
	Priority     TaskPriority   `json:"priority"`
	Owner        string         `json:"owner,omitempty"`
	Assignee     string         `json:"assignee,omitempty"`
	Dependencies []string       `json:"dependencies,omitempty"`
	BlockedBy    []string       `json:"blocked_by,omitempty"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
	StartedAt    *time.Time     `json:"started_at,omitempty"`
	CompletedAt  *time.Time     `json:"completed_at,omitempty"`
	DueAt        *time.Time     `json:"due_at,omitempty"`
	Attempts     int            `json:"attempts"`
	MaxAttempts  int            `json:"max_attempts"`
	LastError    string         `json:"last_error,omitempty"`
	Result       any            `json:"result,omitempty"`
	Metadata     map[string]any `json:"metadata,omitempty"`
	ParentID     string         `json:"parent_id,omitempty"`
	Tags         []string       `json:"tags,omitempty"`
}

type TaskRegistry struct {
	Tasks []TaskMeta `json:"tasks"`
}

// Task tool input/output types

type CreateTaskInput struct {
	Title        string                 `json:"title" doc:"Required. Task title."`
	Description  string                 `json:"description,omitempty" doc:"Optional. Task description."`
	Priority     TaskPriority           `json:"priority,omitempty" doc:"Optional. Task priority. Allowed values: critical, high, medium, low."`
	Dependencies util.StrictStringSlice `json:"dependencies,omitempty" doc:"Optional. JSON array of strings: task IDs that must complete first. Must be a real JSON array, never a stringified array."`
	Assignee     string                 `json:"assignee,omitempty" doc:"Optional. Agent to assign."`
	ParentID     string                 `json:"parent_id,omitempty" doc:"Optional. Parent task ID for hierarchy."`
	Tags         util.StrictStringSlice `json:"tags,omitempty" doc:"Optional. JSON array of strings of task tags. Must be a real JSON array, never a stringified array."`
}

type CreateTaskOutput struct {
	Task TaskMeta `json:"task" doc:"Created task"`
}

type UpdateTaskInput struct {
	ID          string       `json:"id" doc:"Required. Task ID."`
	Title       string       `json:"title,omitempty" doc:"Optional. New title."`
	Description string       `json:"description,omitempty" doc:"Optional. New description."`
	Status      TaskStatus   `json:"status,omitempty" doc:"Optional. New status (transition validated). Allowed values: pending, in_progress, completed, failed, cancelled, skipped, blocked, archived."`
	Priority    TaskPriority `json:"priority,omitempty" doc:"Optional. New priority. Allowed values: critical, high, medium, low."`
	Assignee    string       `json:"assignee,omitempty" doc:"Optional. New assignee."`
	Result      any          `json:"result,omitempty" doc:"Optional. Execution result."`
	Error       string       `json:"error,omitempty" doc:"Optional. Error message if failed."`
}

type UpdateTaskOutput struct {
	Task TaskMeta `json:"task" doc:"Updated task"`
}

type ListTasksInput struct {
	Status   util.StrictStringSlice `json:"status,omitempty" doc:"Optional. JSON array of strings of statuses to filter by (matches any listed status). Allowed values: pending, in_progress, completed, failed, cancelled, skipped, blocked, archived. Must be a real JSON array, never a stringified array."`
	Assignee string                 `json:"assignee,omitempty" doc:"Optional. Filter by assignee."`
	Tags     util.StrictStringSlice `json:"tags,omitempty" doc:"Optional. JSON array of strings of tags to filter by; a task must have ALL listed tags to match. Must be a real JSON array, never a stringified array."`
	ParentID string                 `json:"parent_id,omitempty" doc:"Optional. Filter by parent task ID."`
}

type ListTasksOutput struct {
	Tasks []TaskMeta `json:"tasks" doc:"Matching tasks"`
}

type GetTaskInput struct {
	ID string `json:"id" doc:"Required. Task ID."`
}

type GetTaskOutput struct {
	Task *TaskMeta `json:"task" doc:"Task or null if not found"`
}

type DeleteTaskInput struct {
	ID string `json:"id" doc:"Required. Task ID."`
}

type DeleteTaskOutput struct {
	Success bool `json:"success" doc:"Whether deletion succeeded"`
}

type ArchiveTaskInput struct {
	ID string `json:"id" doc:"Required. Task ID."`
}

type ArchiveTaskOutput struct {
	Task TaskMeta `json:"task" doc:"Archived task"`
}
