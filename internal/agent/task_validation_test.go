package agent

import (
	"reflect"
	"strings"
	"testing"

	"amurru/hakase/internal/util"
	"github.com/google/jsonschema-go/jsonschema"
	adkagent "google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
)

// declarationSchemaOf returns the input schema from a tool's declaration.
func declarationSchemaOf(t *testing.T, toolT tool.Tool) (*jsonschema.Schema, string) {
	t.Helper()
	decl := toolT.(runnableTool).Declaration()
	schema, ok := decl.ParametersJsonSchema.(*jsonschema.Schema)
	if !ok {
		t.Fatalf("ParametersJsonSchema = %T, want *jsonschema.Schema", decl.ParametersJsonSchema)
	}
	return schema, decl.Description
}

// TestTaskToolDocsListEveryAllowedValue pins that the task tool property docs
// and tool descriptions mention every TaskPriority and TaskStatus constant, so
// the docs cannot drift from the validation constants.
func TestTaskToolDocsListEveryAllowedValue(t *testing.T) {
	createTool, err := createTaskTool(nil)
	if err != nil {
		t.Fatalf("createTaskTool: %v", err)
	}
	updateTool, err := updateTaskTool(nil)
	if err != nil {
		t.Fatalf("updateTaskTool: %v", err)
	}
	listTool, err := listTasksTool(nil)
	if err != nil {
		t.Fatalf("listTasksTool: %v", err)
	}

	createSchema, _ := declarationSchemaOf(t, createTool)
	updateSchema, updateDesc := declarationSchemaOf(t, updateTool)
	listSchema, listDesc := declarationSchemaOf(t, listTool)

	check := func(where, text string, values []string) {
		t.Helper()
		for _, v := range values {
			if !strings.Contains(text, v) {
				t.Errorf("%s does not mention %q in %q", where, v, text)
			}
		}
	}

	priorities := TaskPriorityValues()
	statuses := TaskStatusValues()

	check("create_task.priority description", createSchema.Properties["priority"].Description, priorities)
	check("update_task.priority description", updateSchema.Properties["priority"].Description, priorities)
	check("update_task description", updateDesc, priorities)
	check("update_task.status description", updateSchema.Properties["status"].Description, statuses)
	check("update_task description", updateDesc, statuses)
	check("list_tasks.status description", listSchema.Properties["status"].Description, statuses)
	if !strings.Contains(listDesc, "ALL") {
		t.Errorf("list_tasks description should say tags require ALL to match: %q", listDesc)
	}
	if !strings.Contains(listSchema.Properties["tags"].Description, "ALL") {
		t.Errorf("list_tasks.tags description should say tags require ALL to match: %q", listSchema.Properties["tags"].Description)
	}
}

func TestTaskPriorityValidation(t *testing.T) {
	chdirTempTask(t)

	for _, bad := range []TaskPriority{"urgent", "HIGH", "bogus"} {
		if _, err := CreateTask(CreateTaskInput{Title: "t", Priority: bad}); err == nil {
			t.Errorf("CreateTask priority %q accepted, want error", bad)
		} else {
			for _, allowed := range TaskPriorityValues() {
				if !strings.Contains(err.Error(), allowed) {
					t.Errorf("CreateTask error %q missing allowed value %q", err, allowed)
				}
			}
		}
	}

	created, err := CreateTask(CreateTaskInput{Title: "t", Priority: TaskPriorityHigh})
	if err != nil {
		t.Fatalf("CreateTask high: %v", err)
	}
	if created.Priority != TaskPriorityHigh {
		t.Fatalf("priority = %q, want high", created.Priority)
	}

	if _, err := UpdateTask(UpdateTaskInput{ID: created.ID, Priority: "urgent"}); err == nil {
		t.Error("UpdateTask invalid priority accepted, want error")
	} else {
		for _, allowed := range TaskPriorityValues() {
			if !strings.Contains(err.Error(), allowed) {
				t.Errorf("UpdateTask error %q missing allowed value %q", err, allowed)
			}
		}
	}
	if _, err := UpdateTask(UpdateTaskInput{ID: created.ID, Priority: TaskPriorityLow}); err != nil {
		t.Fatalf("UpdateTask low: %v", err)
	}
}

func TestListTasksStatusValidation(t *testing.T) {
	if _, err := ListTasks(ListTasksInput{Status: util.StrictStringSlice{"bogus"}}); err == nil {
		t.Fatal("ListTasks bogus status accepted, want error")
	} else {
		for _, allowed := range TaskStatusValues() {
			if !strings.Contains(err.Error(), allowed) {
				t.Errorf("ListTasks error %q missing allowed value %q", err, allowed)
			}
		}
	}
	chdirTempTask(t)
	if _, err := ListTasks(ListTasksInput{Status: util.StrictStringSlice{string(TaskStatusPending), string(TaskStatusBlocked)}}); err != nil {
		t.Fatalf("ListTasks valid statuses: %v", err)
	}
}

// TestListTasksTagsRequireAllMatch pins the documented ALL-match tag filter:
// filtering by [A, B] must only return tasks carrying both tags, regardless
// of tag order in the task or filter.
func TestListTasksTagsRequireAllMatch(t *testing.T) {
	chdirTempTask(t)

	for _, tc := range []struct {
		title string
		tags  []string
	}{
		{"only-a", []string{"A"}},
		{"a-and-b", []string{"A", "B"}},
		{"only-b", []string{"B"}},
	} {
		if _, err := CreateTask(CreateTaskInput{Title: tc.title, Tags: util.StrictStringSlice(tc.tags)}); err != nil {
			t.Fatalf("CreateTask(%s): %v", tc.title, err)
		}
	}

	for _, filter := range [][]string{{"A", "B"}, {"B", "A"}} {
		tasks, err := ListTasks(ListTasksInput{Tags: util.StrictStringSlice(filter)})
		if err != nil {
			t.Fatalf("ListTasks(%v): %v", filter, err)
		}
		if len(tasks) != 1 || tasks[0].Title != "a-and-b" {
			t.Fatalf("ListTasks(%v) = %+v, want only a-and-b", filter, tasks)
		}
	}
}

// TestCreateTaskToolTolerantArrays proves the model-facing create_task tool
// accepts a stringified JSON array for tags and rejects bracket-garbage
// instead of silently persisting it.
func TestCreateTaskToolTolerantArrays(t *testing.T) {
	chdirTempTask(t)
	toolT, err := createTaskTool(nil)
	if err != nil {
		t.Fatalf("createTaskTool: %v", err)
	}
	rt := toolT.(runnableTool)
	ctx := adkagent.NewContext(&adkagent.ContextMock{})

	_, err = rt.Run(ctx, map[string]any{
		"title": "stringified tags",
		"tags":  `["fcsm", "testing", "completion"]`,
	})
	if err != nil {
		t.Fatalf("create_task stringified array failed: %v", err)
	}
	reg, err := LoadTaskRegistry()
	if err != nil {
		t.Fatalf("LoadTaskRegistry: %v", err)
	}
	if len(reg.Tasks) != 1 {
		t.Fatalf("tasks = %d, want 1", len(reg.Tasks))
	}
	wantTags := []string{"fcsm", "testing", "completion"}
	if !reflect.DeepEqual(reg.Tasks[0].Tags, wantTags) {
		t.Fatalf("persisted tags = %q, want %q", reg.Tasks[0].Tags, wantTags)
	}

	_, err = rt.Run(ctx, map[string]any{
		"title": "bracket garbage",
		"tags":  `[fcsm, testing, completion]`,
	})
	if err == nil {
		t.Fatal("create_task bracket-garbage tags succeeded, want error")
	}
	if !strings.Contains(err.Error(), "JSON array of strings") {
		t.Fatalf("error %q is not actionable", err)
	}
	reg, err = LoadTaskRegistry()
	if err != nil {
		t.Fatalf("LoadTaskRegistry after failure: %v", err)
	}
	if len(reg.Tasks) != 1 {
		t.Fatalf("tasks after failed create = %d, want 1", len(reg.Tasks))
	}
}
