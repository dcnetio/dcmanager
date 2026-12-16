package blockchain

import (
	"context"
	"errors"
	gsrpc "github.com/dcnetio/go-substrate-rpc-client/v4"
	gethrpc "github.com/dcnetio/go-substrate-rpc-client/v4/gethrpc"
	"testing"
	"time"
)

func TestDecodeOnlineCount(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		count uint32
		valid bool
	}{
		{"0x00000000", 0, true},
		{"0x14000000", 20, true},
		{"0x64000000", 100, true},
		{"0x00010000", 256, true},
		{"", 0, false},
		{"0x", 0, false},
		{"0x1400", 0, false},
		{"0x0000000000", 0, false},
		{"0xzz000000", 0, false},
	} {
		got, err := decodeOnlineCount(tc.raw)
		if (err == nil) != tc.valid || got != tc.count {
			t.Fatalf("raw=%q count=%d err=%v", tc.raw, got, err)
		}
	}
}

func TestWaitForChainReady(t *testing.T) {
	calls := 0
	err := waitForChainReady(context.Background(), time.Millisecond, func(context.Context) (bool, error) {
		calls++
		return calls == 2, nil
	})
	if err != nil || calls != 2 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
	failed := errors.New("disconnected")
	err = waitForChainReady(context.Background(), time.Hour, func(context.Context) (bool, error) {
		return false, failed
	})
	if !errors.Is(err, failed) {
		t.Fatalf("lost RPC error: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	err = waitForChainReady(ctx, time.Hour, func(context.Context) (bool, error) { return false, nil })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unbounded wait: %v", err)
	}
}

type testChainHealth struct{}

func (testChainHealth) Health() map[string]bool { return map[string]bool{"isSyncing": false} }
func (testChainHealth) Slow(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Second):
		return nil
	}
}

func TestChainHealthAndCallerDeadline(t *testing.T) {
	server := gethrpc.NewServer()
	defer server.Stop()
	if err := server.RegisterName("system", testChainHealth{}); err != nil {
		t.Fatal(err)
	}
	c := &chainClient{Client: gethrpc.DialInProc(server)}
	defer c.Close()
	if err := waitForChainSyncCompleted(&gsrpc.SubstrateAPI{Client: c}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := c.CallContext(ctx, nil, "system_slow"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lost caller deadline: %v", err)
	}
	if err := waitForChainSyncCompleted(&gsrpc.SubstrateAPI{Client: c}); err != nil {
		t.Fatalf("RPC unavailable after timeout: %v", err)
	}
}
