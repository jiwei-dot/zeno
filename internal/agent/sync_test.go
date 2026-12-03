package agent

import "testing"

func TestTurnFailureUsesAPIError(t *testing.T) {
	stderr := "file:///opt/zeno/node_modules/sdk.mjs:192\nthrow new fe(`The session was not started`)\nError: Claude Code returned an error result: API Error: 402 provider is not configured\n"
	got := turnFailure(stderr, "")
	if got != "Error: Claude Code returned an error result: API Error: 402 provider is not configured" {
		t.Fatalf("got %q", got)
	}
}

func TestParseTurnOutputReadsResult(t *testing.T) {
	out := []byte("" +
		`{"type":"system","subtype":"init","session_id":"11111111-1111-4111-8111-111111111111","skills":["cut-video"]}` + "\n" +
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"先看一下"}]}}` + "\n" +
		`{"type":"result","subtype":"success","session_id":"11111111-1111-4111-8111-111111111111","result":"剪好了"}` + "\n")
	text, id, _, err := parseTurnOutput(out)
	if err != nil {
		t.Fatal(err)
	}
	if text != "剪好了" || id != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("text=%q id=%s", text, id)
	}
}

func TestTurnParserMultiStepAndSubagentFilter(t *testing.T) {
	lines := []string{
		`{"type":"system","subtype":"init","session_id":"11111111-1111-4111-8111-111111111111"}`,
		// Step 1 streams thinking + commentary pre-tool text + tool_use
		`{"type":"stream_event","parent_tool_use_id":null,"event":{"type":"message_start","message":{"id":"msg_1"}}}`,
		`{"type":"stream_event","parent_tool_use_id":null,"event":{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"First "}}}`,
		`{"type":"stream_event","parent_tool_use_id":null,"event":{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"thought."}}}`,
		`{"type":"stream_event","parent_tool_use_id":null,"event":{"type":"content_block_stop","index":0}}`,
		`{"type":"stream_event","parent_tool_use_id":null,"event":{"type":"content_block_start","index":1,"content_block":{"type":"text","text":"Let me check."}}}`,
		`{"type":"stream_event","parent_tool_use_id":null,"event":{"type":"content_block_stop","index":1}}`,
		`{"type":"assistant","uuid":"a1","parent_tool_use_id":null,"message":{"id":"msg_1","model":"claude-sonnet-4-5","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"First thought."},{"type":"text","text":"Let me check."},{"type":"tool_use","id":"tu_1","name":"mcp__cloud_computer__bash_exec","input":{"cmd":"ls -la"}}]}}`,
		// Subagent frame must be ignored
		`{"type":"assistant","uuid":"a_sub","parent_tool_use_id":"tu_1","message":{"id":"msg_sub","model":"claude-sonnet-4-5","stop_reason":"end_turn","content":[{"type":"text","text":"subagent noise"}]}}`,
		// Synthetic goal ack must be ignored
		`{"type":"assistant","uuid":"a_syn","parent_tool_use_id":null,"message":{"id":"msg_syn","model":"<synthetic>","stop_reason":"end_turn","content":[{"type":"text","text":"Goal set"}]}}`,
		// Tool result with structured stdout/stderr
		`{"type":"user","uuid":"u1","parent_tool_use_id":null,"tool_use_result":{"stdout":"file.txt\n","stderr":""},"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":[]}]}}`,
		// Step 2: snapshot-only assistant message (no stream_event) — must still emit!
		`{"type":"assistant","uuid":"a2","parent_tool_use_id":null,"message":{"id":"msg_2","model":"claude-sonnet-4-5","stop_reason":"end_turn","content":[{"type":"thinking","thinking":"All good."},{"type":"text","text":"Done checking."}]}}`,
	}

	p := newTurnParser()
	var events []Event
	for _, l := range lines {
		if err := p.consumeLine([]byte(l), func(ev Event) { events = append(events, ev) }); err != nil {
			t.Fatal(err)
		}
	}
	reply := p.reply()
	if reply.Text != "Done checking." {
		t.Fatalf("expected final answer 'Done checking.', got %q", reply.Text)
	}
	if reply.Thinking != "First thought.\n\nAll good." {
		t.Fatalf("unexpected thinking %q", reply.Thinking)
	}
	if len(reply.Steps) != 1 || reply.Steps[0].Output != "file.txt" {
		t.Fatalf("unexpected steps %+v", reply.Steps)
	}

	var phases []string
	var texts []string
	for _, ev := range events {
		if ev.Kind == EventTextDelta {
			texts = append(texts, ev.Text)
		}
		if ev.Kind == EventTextEnd && ev.Phase != "" {
			phases = append(phases, ev.Phase)
		}
	}
	if len(texts) != 2 || texts[0] != "Let me check." || texts[1] != "Done checking." {
		t.Fatalf("unexpected streamed+snapshot texts: %v", texts)
	}
	if len(phases) != 2 || phases[0] != "commentary" || phases[1] != "final_answer" {
		t.Fatalf("unexpected phases: %v", phases)
	}
}
