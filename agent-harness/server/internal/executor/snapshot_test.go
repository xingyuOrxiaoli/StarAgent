package executor

import (
	"testing"

	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
)

func TestBuildSnapshotRefScrubAndClip(t *testing.T) {
	raw := RawPage{
		URL:   "https://example.test/form",
		Title: "申领单",
		Elements: []RawElement{
			{DOMPath: "input#phone", Role: "textbox", Name: "手机号", Value: "13812345678", Interactive: true},
			{DOMPath: "input#pwd", Role: "textbox", Name: "password", Value: "should-not-leak", Interactive: true},
		},
		VisibleText: "联系人 13812345678",
	}
	snap := BuildSnapshot(raw, "t1", "s1")
	if len(snap.Elements) != 2 || !snap.PIIScrubbed || snap.StateHash == "" {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if snap.Elements[0].Ref != contract.StableRef("input#phone", "textbox", "手机号") {
		t.Fatal("ref must be deterministic from dom_path+role+name")
	}
	if snap.Elements[0].Value == "13812345678" || snap.VisibleText == "联系人 13812345678" {
		t.Fatal("PII leaked into snapshot")
	}
	el, ok := FindByRef(snap, snap.Elements[1].Ref)
	if !ok || el.DOMPath != "input#pwd" {
		t.Fatal("FindByRef failed")
	}
}

func TestBuildSnapshotClipsToMaxElements(t *testing.T) {
	raw := RawPage{URL: "https://example.test"}
	for i := 0; i < MaxElements+20; i++ {
		raw.Elements = append(raw.Elements, RawElement{DOMPath: "input#" + string(rune('a'+i%26)), Role: "textbox", Interactive: true})
	}
	snap := BuildSnapshot(raw, "t1", "s1")
	if len(snap.Elements) != MaxElements || !snap.Truncated {
		t.Fatalf("expected clipping to %d, got %d truncated=%v", MaxElements, len(snap.Elements), snap.Truncated)
	}
}

func TestNormalizeURL(t *testing.T) {
	if _, err := NormalizeURL("javascript:alert(1)"); err == nil {
		t.Fatal("dangerous scheme must be rejected")
	}
	if got, err := NormalizeURL("https://example.test/"); err != nil || got != "https://example.test/" {
		t.Fatalf("unexpected: %q %v", got, err)
	}
}
