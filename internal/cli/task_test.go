package cli

import (
	"reflect"
	"testing"
)

func TestParseTaskListStatusesLowercases(t *testing.T) {
	got := parseTaskListStatuses(" Pending, IN_PROGRESS , ,Blocked ")
	want := []string{"pending", "in_progress", "blocked"}
	if !reflect.DeepEqual([]string(got), want) {
		t.Fatalf("parseTaskListStatuses = %q, want %q", got, want)
	}
	if got := parseTaskListStatuses(""); got != nil {
		t.Fatalf("parseTaskListStatuses(empty) = %v, want nil", got)
	}
}
