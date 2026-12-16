package agent

import (
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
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
	if _, err := ListTasks(ListTasksInput{Status: []TaskStatus{"bogus"}}); err == nil {
		t.Fatal("ListTasks bogus status accepted, want error")
	} else {
		for _, allowed := range TaskStatusValues() {
			if !strings.Contains(err.Error(), allowed) {
				t.Errorf("ListTasks error %q missing allowed value %q", err, allowed)
			}
		}
	}
	chdirTempTask(t)
	if _, err := ListTasks(ListTasksInput{Status: []TaskStatus{TaskStatusPending, TaskStatusBlocked}}); err != nil {
		t.Fatalf("ListTasks valid statuses: %v", err)
	}
}
