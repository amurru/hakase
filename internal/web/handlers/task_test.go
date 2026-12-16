package handlers

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	hakaseagent "amurru/hakase/internal/agent"

	"github.com/go-chi/chi/v5"
)

// chdirTempTaskAPI isolates ./tasks.json into a fresh temp dir.
func chdirTempTaskAPI(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
}

// TestTaskAPIValidationErrorsReturn400 pins that caller input validation
// failures from the agent task layer map to HTTP 400, not 500.
func TestTaskAPIValidationErrorsReturn400(t *testing.T) {
	chdirTempTaskAPI(t)
	r := chi.NewRouter()
	RegisterTaskRoutes(r)

	// Create with an invalid priority must be 400.
	req := httptest.NewRequest(http.MethodPost, "/tasks", strings.NewReader(`{"title":"bad","priority":"urgent"}`))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("create invalid priority status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "invalid priority") {
		t.Fatalf("create invalid priority body = %q, want invalid priority detail", rec.Body.String())
	}

	created, err := hakaseagent.CreateTask(hakaseagent.CreateTaskInput{Title: "valid"})
	if err != nil {
		t.Fatalf("CreateTask valid: %v", err)
	}

	// Update with an invalid priority must be 400.
	req = httptest.NewRequest(http.MethodPatch, "/tasks/"+created.ID, strings.NewReader(`{"priority":"urgent"}`))
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("update invalid priority status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "invalid priority") {
		t.Fatalf("update invalid priority body = %q, want invalid priority detail", rec.Body.String())
	}

	// Update with an invalid status must be 400.
	req = httptest.NewRequest(http.MethodPatch, "/tasks/"+created.ID, strings.NewReader(`{"status":"bogus"}`))
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("update invalid status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "invalid") {
		t.Fatalf("update invalid status body = %q, want validation detail", rec.Body.String())
	}

	// An invalid priority whose value contains "not found" is still a
	// validation error (400), not a task-lookup 404.
	req = httptest.NewRequest(http.MethodPatch, "/tasks/"+created.ID, strings.NewReader(`{"priority":"not found"}`))
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("update priority not found status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "allowed values") {
		t.Fatalf("update priority not found body = %q, want allowed values", rec.Body.String())
	}

	// A genuine missing task still maps to 404.
	req = httptest.NewRequest(http.MethodPatch, "/tasks/missing-task", strings.NewReader(`{"title":"new"}`))
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("update missing task status = %d, want 404: %s", rec.Code, rec.Body.String())
	}
}
