package main

import "testing"

func TestFindEntry_Found(t *testing.T) {
	raw, ok := findEntry([]string{"1|10|a", "1|11|b"}, "11")
	if !ok || raw != "1|11|b" {
		t.Fatalf("got %q, %v; want %q, true", raw, ok, "1|11|b")
	}
}

// Legacy entries have an empty messageID, so an empty lookup ID must not
// "find" them.
func TestFindEntry_IgnoresLegacy(t *testing.T) {
	raw, ok := findEntry([]string{"legacy text"}, "")
	if ok || raw != "" {
		t.Fatalf("got %q, %v; want \"\", false", raw, ok)
	}
}

func TestFindSimilar_SkipsOwnEntry(t *testing.T) {
	prev := []string{"1|10|spam", "1|11|spam"}
	got := findSimilar("spam", prev, "11", 0.85)
	if len(got) != 1 || got[0].messageID != "10" {
		t.Fatalf("got %+v; want one entry with messageID 10", got)
	}
}

func TestFindSimilar_NoSkip(t *testing.T) {
	prev := []string{"1|10|spam", "1|11|spam"}
	got := findSimilar("spam", prev, "", 0.85)
	if len(got) != 2 {
		t.Fatalf("got %d results; want 2", len(got))
	}
}

func TestPlanUpdate_NotCached(t *testing.T) {
	_, action := planUpdate([]string{"1|10|a"}, "99", "b")
	if action != updateSkip {
		t.Fatalf("got %v; want updateSkip", action)
	}
}

// Discord also sends an update when an embed unfurls; the text is the same,
// so nothing should change.
func TestPlanUpdate_Unchanged(t *testing.T) {
	_, action := planUpdate([]string{"1|10|a"}, "10", "a")
	if action != updateSkip {
		t.Fatalf("got %v; want updateSkip", action)
	}
}

func TestPlanUpdate_Empty(t *testing.T) {
	oldRaw, action := planUpdate([]string{"1|10|a"}, "10", "")
	if oldRaw != "1|10|a" || action != updateRemove {
		t.Fatalf("got %q, %v; want \"1|10|a\", updateRemove", oldRaw, action)
	}
}

func TestPlanUpdate_Changed(t *testing.T) {
	oldRaw, action := planUpdate([]string{"1|10|a"}, "10", "b")
	if oldRaw != "1|10|a" || action != updateReplace {
		t.Fatalf("got %q, %v; want \"1|10|a\", updateReplace", oldRaw, action)
	}
}

// Content may itself contain "|"; parseEntry splits into at most 3 parts,
// so the stored content "a|b" must compare equal to the new content "a|b".
func TestPlanUpdate_ContentWithPipe(t *testing.T) {
	_, action := planUpdate([]string{"1|10|a|b"}, "10", "a|b")
	if action != updateSkip {
		t.Fatalf("got %v; want updateSkip", action)
	}
}
