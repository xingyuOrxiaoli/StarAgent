package contract

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestStableRefDeterministic(t *testing.T) {
	a := StableRef("body>form>input[1]", "textbox", "手机号")
	b := StableRef("body>form>input[1]", "textbox", "手机号")
	c := StableRef("body>form>input[2]", "textbox", "手机号")
	if a != b {
		t.Fatalf("expected deterministic ref, got %s vs %s", a, b)
	}
	if a == c {
		t.Fatalf("different dom_path must produce different ref")
	}
	if !strings.HasPrefix(a, "ref_") || len(a) != 16 {
		t.Fatalf("unexpected ref format: %s", a)
	}
}

func TestStateHashChangesWithValue(t *testing.T) {
	s := &PageSnapshot{URL: "https://example.test/form", Elements: []Element{
		{Ref: "ref_1", Value: "old", Interactive: true},
	}}
	h1 := StateHash(s)
	s.Elements[0].Value = "new"
	h2 := StateHash(s)
	if h1 == h2 {
		t.Fatal("state hash must change when an interactive element value changes")
	}
}

func TestScrubPII(t *testing.T) {
	in := "姓名张三 手机 13812345678 邮箱 zhang@test.com password=abc123"
	out := ScrubPII(in)
	for _, forbidden := range []string{"13812345678", "zhang@test.com", "abc123"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("PII leaked: %s in %s", forbidden, out)
		}
	}
}

func TestValidateAction(t *testing.T) {
	cases := []struct {
		a       Action
		wantErr bool
	}{
		{Action{Type: ActionFill, Ref: "ref_1"}, false},
		{Action{Type: ActionFill}, true},
		{Action{Type: ActionGoto, URL: "https://example.test"}, false},
		{Action{Type: ActionGoto, URL: "javascript:alert(1)"}, true},
		{Action{Type: ActionType("hack")}, true},
		{Action{Type: ActionFinish}, false},
	}
	for _, tc := range cases {
		err := ValidateAction(tc.a)
		if (err != nil) != tc.wantErr {
			t.Fatalf("ValidateAction(%+v) err=%v wantErr=%v", tc.a, err, tc.wantErr)
		}
	}
}

func TestSnapshotRoundTrip(t *testing.T) {
	s := PageSnapshot{
		TaskID: "t1", SessionID: "s1", URL: "https://example.test",
		Elements: []Element{{Ref: StableRef("p", "button", "查询"), Role: "button", Name: "查询", Interactive: true}},
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var got PageSnapshot
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Elements) != 1 || got.Elements[0].Ref != s.Elements[0].Ref {
		t.Fatalf("round trip mismatch: %+v", got)
	}
}
