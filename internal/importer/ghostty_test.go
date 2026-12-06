package importer

import (
	"reflect"
	"testing"
)

func TestParseProcStat(t *testing.T) {
	comm, ppid, ok := parseProcStat("12345 (my (weird) proc) S 999 123 456")
	if !ok || comm != "my (weird) proc" || ppid != 999 {
		t.Fatalf("unexpected parse: comm=%q ppid=%d ok=%v", comm, ppid, ok)
	}
}

func TestBuildResumeCmd(t *testing.T) {
	tests := []struct {
		comm string
		argv []string
		want []string
	}{
		{
			comm: "agy",
			argv: []string{"agy", "--dangerously-skip-permissions"},
			want: []string{"agy", "-c", "--dangerously-skip-permissions"},
		},
		{
			comm: "agy",
			argv: []string{"agy", "-c", "--dangerously-skip-permissions"},
			want: []string{"agy", "-c", "--dangerously-skip-permissions"},
		},
		{
			comm: "claude",
			argv: []string{"claude", "--dangerously-skip-permissions"},
			want: []string{"claude", "-c", "--dangerously-skip-permissions"},
		},
		{
			comm: "codex",
			argv: []string{"codex", "--yolo"},
			want: []string{"codex", "resume", "--last", "--yolo"},
		},
		{
			comm: "ssh",
			argv: []string{"ssh", "192.168.0.204"},
			want: []string{"ssh", "192.168.0.204"},
		},
		{
			comm: "sleep",
			argv: []string{"sleep", "10"},
			want: nil,
		},
	}

	for _, tc := range tests {
		got := BuildResumeCmd(tc.comm, tc.argv)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("BuildResumeCmd(%q, %v) = %v, want %v", tc.comm, tc.argv, got, tc.want)
		}
	}
}

func TestAssignSuggestedNames(t *testing.T) {
	tabs := []Tab{
		{Cwd: "/home/u/github/pequalnp", ChildComm: "agy"},
		{Cwd: "/home/u/github/token-gen", ChildComm: "agy"},
		{Cwd: "/home/u/github/token-gen", ChildComm: "codex"},
		{Cwd: "/home/u/github/cac", ChildComm: ""},
	}
	AssignSuggestedNames(tabs)
	got := []string{tabs[0].SuggestedName, tabs[1].SuggestedName, tabs[2].SuggestedName, tabs[3].SuggestedName}
	want := []string{"pequalnp", "token-gen-agy", "token-gen-codex", "cac"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("AssignSuggestedNames = %v, want %v", got, want)
	}
}

func TestClassifyActivity(t *testing.T) {
	idle := Tab{TTYIdleSec: 600}
	classifyActivity(&idle)
	if idle.Active {
		t.Fatalf("expected idle tab, got active: %s", idle.ActiveReason)
	}

	streaming := Tab{TTYIdleSec: 5}
	classifyActivity(&streaming)
	if !streaming.Active {
		t.Fatal("expected recently active TTY to be marked active")
	}

	working := Tab{TTYIdleSec: 2000, WorkChildren: []string{"clab"}}
	classifyActivity(&working)
	if !working.Active || working.ActiveReason != "running clab" {
		t.Fatalf("expected active running clab, got %+v", working)
	}

	self := Tab{TTYIdleSec: 5000, IsSelf: true}
	classifyActivity(&self)
	if !self.Active || self.ActiveReason != "self" {
		t.Fatalf("expected active self, got %+v", self)
	}
}
