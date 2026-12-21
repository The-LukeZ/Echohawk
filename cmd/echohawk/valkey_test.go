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
