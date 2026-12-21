package main

import (
	"context"
	"fmt"
	"os"
	"testing"

	valkey "github.com/valkey-io/valkey-go"
)

// newTestValkey connects to the Valkey instance named by VALKEY_TEST_ADDR
// (e.g. localhost:6379). Without it the test is skipped, so a plain
// `go test ./...` still works on machines with no Valkey running.
// t.Cleanup is Go's equivalent of an afterEach hook scoped to one test.
func newTestValkey(t *testing.T) valkey.Client {
	t.Helper()
	addr := os.Getenv("VALKEY_TEST_ADDR")
	if addr == "" {
		t.Skip("VALKEY_TEST_ADDR not set; skipping Valkey test")
	}
	vk, err := valkey.NewClient(valkey.ClientOption{InitAddress: []string{addr}})
	if err != nil {
		t.Fatalf("connect to Valkey at %s: %v", addr, err)
	}
	t.Cleanup(vk.Close)
	return vk
}

func TestMarkCounted_OncePerMessage(t *testing.T) {
	ctx := context.Background()
	vk := newTestValkey(t)
	c := &Checker{vk: vk}
	user := "u-" + t.Name()
	key := fmt.Sprintf("user:%s:counted", user)
	t.Cleanup(func() { vk.Do(ctx, vk.B().Del().Key(key).Build()) })

	if added, err := c.markCounted(ctx, user, "10"); err != nil || !added {
		t.Fatalf("first markCounted(10) = %v, %v; want true, nil", added, err)
	}
	if added, err := c.markCounted(ctx, user, "10"); err != nil || added {
		t.Fatalf("second markCounted(10) = %v, %v; want false, nil", added, err)
	}
	if added, err := c.markCounted(ctx, user, "11"); err != nil || !added {
		t.Fatalf("markCounted(11) = %v, %v; want true, nil", added, err)
	}

	ttl, err := vk.Do(ctx, vk.B().Ttl().Key(key).Build()).AsInt64()
	if err != nil {
		t.Fatalf("TTL: %v", err)
	}
	if ttl <= 0 || ttl > 3600 {
		t.Fatalf("TTL = %d; want 0 < ttl <= 3600", ttl)
	}
}

// seedList replaces key with entries (in LRANGE order) and deletes it after the test.
func seedList(t *testing.T, vk valkey.Client, key string, entries ...string) {
	t.Helper()
	ctx := context.Background()
	vk.Do(ctx, vk.B().Del().Key(key).Build())
	if err := vk.Do(ctx, vk.B().Rpush().Key(key).Element(entries...).Build()).Error(); err != nil {
		t.Fatalf("seed %s: %v", key, err)
	}
	t.Cleanup(func() { vk.Do(ctx, vk.B().Del().Key(key).Build()) })
}

func readList(t *testing.T, vk valkey.Client, key string) []string {
	t.Helper()
	got, err := vk.Do(context.Background(), vk.B().Lrange().Key(key).Start(0).Stop(-1).Build()).AsStrSlice()
	if err != nil {
		t.Fatalf("LRANGE %s: %v", key, err)
	}
	return got
}

func TestReplaceEntry_SwapsInPlace(t *testing.T) {
	vk := newTestValkey(t)
	c := &Checker{vk: vk}
	key := "list-" + t.Name()
	seedList(t, vk, key, "1|12|c", "1|11|b", "1|10|a")

	ok, err := c.replaceEntry(context.Background(), key, "1|11|b", "1|11|x")
	if err != nil || !ok {
		t.Fatalf("replaceEntry = %v, %v; want true, nil", ok, err)
	}
	want := []string{"1|12|c", "1|11|x", "1|10|a"}
	if got := readList(t, vk, key); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("list = %q; want %q", got, want)
	}
}

func TestReplaceEntry_MissingOld(t *testing.T) {
	vk := newTestValkey(t)
	c := &Checker{vk: vk}
	key := "list-" + t.Name()
	seedList(t, vk, key, "1|10|a")

	ok, err := c.replaceEntry(context.Background(), key, "1|11|b", "1|11|x")
	if err != nil || ok {
		t.Fatalf("replaceEntry = %v, %v; want false, nil", ok, err)
	}
	if got := readList(t, vk, key); len(got) != 1 || got[0] != "1|10|a" {
		t.Fatalf("list = %q; want [1|10|a]", got)
	}
}

// applyEdit must compare against the list as it is after the swap, not the
// snapshot read before it. Here message 20 was edited by a concurrent
// handler after our snapshot, so only a fresh read can see its new text.
func TestApplyEdit_SeesConcurrentEdit(t *testing.T) {
	ctx := context.Background()
	vk := newTestValkey(t)
	c := &Checker{vk: vk}
	key := "user:" + t.Name() + ":messages"
	seedList(t, vk, key, "1|20|buy cheap nitro", "1|10|hello there")

	similar, ok, err := c.applyEdit(ctx, key, "1|10|hello there", "1|10|buy cheap nitro", "10", "buy cheap nitro", 0.8)
	if err != nil || !ok {
		t.Fatalf("applyEdit = %v, %v; want ok, nil", ok, err)
	}
	if len(similar) != 1 || similar[0].messageID != "20" {
		t.Fatalf("similar = %+v; want only message 20", similar)
	}
	if got := readList(t, vk, key); len(got) != 2 || got[1] != "1|10|buy cheap nitro" {
		t.Fatalf("list = %q; want entry 10 replaced in place", got)
	}
}

// When the old entry is gone, applyEdit reports not-ok and compares nothing.
func TestApplyEdit_MissingOld(t *testing.T) {
	ctx := context.Background()
	vk := newTestValkey(t)
	c := &Checker{vk: vk}
	key := "user:" + t.Name() + ":messages"
	seedList(t, vk, key, "1|20|buy cheap nitro")

	similar, ok, err := c.applyEdit(ctx, key, "1|10|hello", "1|10|buy cheap nitro", "10", "buy cheap nitro", 0.8)
	if err != nil || ok || similar != nil {
		t.Fatalf("applyEdit = %v, %v, %v; want nil, false, nil", similar, ok, err)
	}
}
