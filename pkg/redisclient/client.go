// Package redisclient 对 go-redis 做一层最小抽象，方便在单测中用 fake 替换。
package redisclient

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// Client 描述集群初始化流程需要的 Redis 操作集合。
// 保持最小面：仅覆盖 reconciler 使用到的命令，便于测试。
type Client interface {
	ClusterMeet(ctx context.Context, host, port string) error
	ClusterAddSlots(ctx context.Context, slots ...int32) error
	ClusterMyID(ctx context.Context) (string, error)
	ClusterReplicate(ctx context.Context, masterID string) error
	Close() error
}

// Factory 根据地址+密码创建一个 Client。
type Factory func(addr, password string) Client

// DefaultFactory 用 go-redis 建立真实连接。
func DefaultFactory(addr, password string) Client {
	c := redis.NewClient(&redis.Options{
		Addr:         addr,
		Password:     password,
		DialTimeout:  5 * time.Second,
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 5 * time.Second,
	})
	return &goRedisClient{c: c}
}

type goRedisClient struct {
	c *redis.Client
}

func (g *goRedisClient) ClusterMeet(ctx context.Context, host, port string) error {
	return g.c.Do(ctx, "CLUSTER", "MEET", host, port).Err()
}

func (g *goRedisClient) ClusterAddSlots(ctx context.Context, slots ...int32) error {
	args := make([]interface{}, 0, len(slots)+2)
	args = append(args, "CLUSTER", "ADDSLOTS")
	for _, s := range slots {
		args = append(args, s)
	}
	return g.c.Do(ctx, args...).Err()
}

func (g *goRedisClient) ClusterMyID(ctx context.Context) (string, error) {
	return g.c.Do(ctx, "CLUSTER", "MYID").Text()
}

func (g *goRedisClient) ClusterReplicate(ctx context.Context, masterID string) error {
	return g.c.Do(ctx, "CLUSTER", "REPLICATE", masterID).Err()
}

func (g *goRedisClient) Close() error {
	return g.c.Close()
}

// ============================================================================
// FakeClient —— 单测用
// ============================================================================

// FakeCall 记录每次命令调用，供断言。
type FakeCall struct {
	Addr string
	Cmd  string
	Args []string
}

// FakeState 是共享的内存状态，多个 FakeClient 实例共享同一份记录。
type FakeState struct {
	mu     sync.Mutex
	Calls  []FakeCall
	NodeID map[string]string // addr -> node id
	// FailMeet / FailAddSlots / FailMyID / FailReplicate 可让指定 addr 命令失败
	FailMeet      map[string]error
	FailAddSlots  map[string]error
	FailMyID      map[string]error
	FailReplicate map[string]error
}

func NewFakeState() *FakeState {
	return &FakeState{
		NodeID:        make(map[string]string),
		FailMeet:      make(map[string]error),
		FailAddSlots:  make(map[string]error),
		FailMyID:      make(map[string]error),
		FailReplicate: make(map[string]error),
	}
}

func (s *FakeState) record(c FakeCall) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Calls = append(s.Calls, c)
}

// CallsFor 返回某个 addr 上的调用记录。
func (s *FakeState) CallsFor(addr string) []FakeCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []FakeCall
	for _, c := range s.Calls {
		if c.Addr == addr {
			out = append(out, c)
		}
	}
	return out
}

// NewFakeFactory 返回一个 Factory，其所有返回的 client 都共享同一个 state。
func NewFakeFactory(state *FakeState) Factory {
	return func(addr, _ string) Client {
		return &fakeClient{addr: addr, state: state}
	}
}

type fakeClient struct {
	addr  string
	state *FakeState
}

func (f *fakeClient) ClusterMeet(_ context.Context, host, port string) error {
	f.state.record(FakeCall{Addr: f.addr, Cmd: "MEET", Args: []string{host, port}})
	if err, ok := f.state.FailMeet[f.addr]; ok {
		return err
	}
	return nil
}

func (f *fakeClient) ClusterAddSlots(_ context.Context, slots ...int32) error {
	args := make([]string, 0, len(slots))
	for _, s := range slots {
		args = append(args, int32ToString(s))
	}
	f.state.record(FakeCall{Addr: f.addr, Cmd: "ADDSLOTS", Args: args})
	if err, ok := f.state.FailAddSlots[f.addr]; ok {
		return err
	}
	return nil
}

func (f *fakeClient) ClusterMyID(_ context.Context) (string, error) {
	f.state.record(FakeCall{Addr: f.addr, Cmd: "MYID"})
	if err, ok := f.state.FailMyID[f.addr]; ok {
		return "", err
	}
	f.state.mu.Lock()
	id, ok := f.state.NodeID[f.addr]
	f.state.mu.Unlock()
	if !ok {
		id = "node-" + f.addr
	}
	return id, nil
}

func (f *fakeClient) ClusterReplicate(_ context.Context, masterID string) error {
	f.state.record(FakeCall{Addr: f.addr, Cmd: "REPLICATE", Args: []string{masterID}})
	if err, ok := f.state.FailReplicate[f.addr]; ok {
		return err
	}
	return nil
}

func (f *fakeClient) Close() error { return nil }

func int32ToString(i int32) string {
	return strconv.FormatInt(int64(i), 10)
}
