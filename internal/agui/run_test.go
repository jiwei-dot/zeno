package agui

import "testing"

func TestRunSeparatesReasoningTextToolStepAndActivity(t *testing.T) {
	run := NewRun("thread-1", "run-1", "item-1")
	var all []Event
	push := func(evs []Event) { all = append(all, evs...) }
	push(run.Start())
	push(run.OnPhase("thinking"))
	push(run.OnThinking("plan"))
	push(run.OnPhase("responding"))
	push(run.OnText("hello"))
	push(run.OnPhase("tool"))
	push(run.OnToolStart("s1", "bash_exec", nil))
	push(run.OnToolStart("s1", "bash_exec", map[string]any{"cmd": "ls"}))
	push(run.OnToolEnd("s1", "bash_exec", map[string]any{"cmd": "ls"}, "a.txt", false))
	push(run.OnText("done"))
	push(run.Finish("completed", ""))

	var got []string
	var argDelta string
	var argCount int
	for _, ev := range all {
		kind, _ := ev["type"].(string)
		got = append(got, kind)
		if kind == "TOOL_CALL_ARGS" {
			argCount++
			argDelta, _ = ev["delta"].(string)
		}
		if meta, _ := ev["metadata"].(map[string]any); meta["itemId"] != "item-1" {
			t.Fatalf("%s missing itemId: %#v", kind, ev["metadata"])
		}
	}
	want := []string{
		"RUN_STARTED",
		"STEP_STARTED",
		"ACTIVITY_SNAPSHOT",
		"REASONING_START",
		"REASONING_MESSAGE_START",
		"REASONING_MESSAGE_CONTENT",
		"STEP_FINISHED",
		"STEP_STARTED",
		"ACTIVITY_SNAPSHOT",
		"REASONING_MESSAGE_END",
		"TEXT_MESSAGE_START",
		"TEXT_MESSAGE_CONTENT",
		"STEP_FINISHED",
		"STEP_STARTED",
		"ACTIVITY_SNAPSHOT",
		"TEXT_MESSAGE_END",
		"TOOL_CALL_START",
		"TOOL_CALL_ARGS",
		"TOOL_CALL_END",
		"TOOL_CALL_RESULT",
		"TEXT_MESSAGE_START",
		"TEXT_MESSAGE_CONTENT",
		"TEXT_MESSAGE_END",
		"REASONING_END",
		"STEP_FINISHED",
		"RUN_FINISHED",
	}
	if len(got) != len(want) {
		t.Fatalf("events:\n got %v\nwant %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("at %d: got %s want %s\nall %v", i, got[i], want[i], got)
		}
	}
	if argCount != 1 || argDelta != `{"cmd":"ls"}` {
		t.Fatalf("args count=%d delta=%q", argCount, argDelta)
	}
}

func TestRunFailureAndCancel(t *testing.T) {
	failed := NewRun("t", "r", "i").Finish("failed", "boom")
	last := failed[len(failed)-1]
	if last["type"] != "RUN_ERROR" || last["message"] != "boom" {
		t.Fatalf("fail: %#v", last)
	}
	stopped := NewRun("t", "r", "i").Finish("stopped", "")
	last = stopped[len(stopped)-1]
	outcome, _ := last["outcome"].(map[string]any)
	if last["type"] != "RUN_FINISHED" || outcome["type"] != "cancelled" {
		t.Fatalf("cancel: %#v", last)
	}
}
