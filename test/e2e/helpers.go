package e2e

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// ClusterNodeInfo represents a parsed line from CLUSTER NODES
type ClusterNodeInfo struct {
	ID          string
	Addr        string // ip:port
	Flags       string
	Master      string // "-" if master
	PingSent    int64
	PongRecv    int64
	ConfigEpoch int64
	LinkState   string
	Slots       []string
}

// parseClusterNodes parses the output of CLUSTER NODES into structured records
func parseClusterNodes(output string) []ClusterNodeInfo {
	var nodes []ClusterNodeInfo
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 8 {
			continue
		}

		// addr may contain @busport suffix, strip it
		addr := fields[1]
		if idx := strings.Index(addr, "@"); idx > 0 {
			addr = addr[:idx]
		}

		pingSent, _ := strconv.ParseInt(fields[4], 10, 64)
		pongRecv, _ := strconv.ParseInt(fields[5], 10, 64)
		configEpoch, _ := strconv.ParseInt(fields[6], 10, 64)

		node := ClusterNodeInfo{
			ID:          fields[0],
			Addr:        addr,
			Flags:       fields[2],
			Master:      fields[3],
			PingSent:    pingSent,
			PongRecv:    pongRecv,
			ConfigEpoch: configEpoch,
			LinkState:   fields[7],
		}
		if len(fields) > 8 {
			node.Slots = fields[8:]
		}
		nodes = append(nodes, node)
	}
	return nodes
}

// getMyself returns the node flagged as "myself" from CLUSTER NODES
func getMyself(nodes []ClusterNodeInfo) *ClusterNodeInfo {
	for i := range nodes {
		if strings.Contains(nodes[i].Flags, "myself") {
			return &nodes[i]
		}
	}
	return nil
}

// clusterInfo parses CLUSTER INFO into a map
func clusterInfo(ctx context.Context, c *redis.Client) (map[string]string, error) {
	result, err := c.ClusterInfo(ctx).Result()
	if err != nil {
		return nil, err
	}

	info := make(map[string]string)
	for _, line := range strings.Split(result, "\r\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, ":", 2)
		if len(parts) == 2 {
			info[parts[0]] = parts[1]
		}
	}
	return info, nil
}

// waitForClusterState polls CLUSTER INFO on a client until cluster_state matches desired state
func waitForClusterState(ctx context.Context, c *redis.Client, desired string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		info, err := clusterInfo(ctx, c)
		if err == nil && info["cluster_state"] == desired {
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return fmt.Errorf("cluster_state did not become %q within %v", desired, timeout)
}

// waitForClusterOK waits for cluster_state=ok on all given clients
func waitForClusterOK(ctx context.Context, clients []*redis.Client, timeout time.Duration) error {
	for i, c := range clients {
		if err := waitForClusterState(ctx, c, "ok", timeout); err != nil {
			return fmt.Errorf("node %d: %w", i, err)
		}
	}
	return nil
}

// newClient creates a redis client for the given addr
func newClient(addr, password string) *redis.Client {
	return redis.NewClient(&redis.Options{
		Addr:         addr,
		Password:     password,
		DialTimeout:  5 * time.Second,
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 5 * time.Second,
	})
}

// countSlotKeys counts keys in all 16384 slots on a node
func countSlotKeys(ctx context.Context, c *redis.Client) (int64, error) {
	var total int64
	for slot := 0; slot < 16384; slot++ {
		n, err := c.ClusterCountKeysInSlot(ctx, slot).Result()
		if err != nil {
			return 0, fmt.Errorf("CLUSTER COUNTKEYSINSLOT %d: %w", slot, err)
		}
		total += n
	}
	return total, nil
}

// getNodeRole returns "master" or "slave" from INFO replication
func getNodeRole(ctx context.Context, c *redis.Client) (string, error) {
	info, err := c.Info(ctx, "replication").Result()
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(info, "\r\n") {
		if strings.HasPrefix(line, "role:") {
			return strings.TrimPrefix(line, "role:"), nil
		}
	}
	return "", fmt.Errorf("role not found in INFO replication")
}

// waitForRole polls until node's role matches desired
func waitForRole(ctx context.Context, c *redis.Client, desired string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		role, err := getNodeRole(ctx, c)
		if err == nil && role == desired {
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return fmt.Errorf("role did not become %q within %v", desired, timeout)
}

// waitForReplicaSync waits until replica's master_link_status = "up"
func waitForReplicaSync(ctx context.Context, c *redis.Client, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		info, err := c.Info(ctx, "replication").Result()
		if err == nil && strings.Contains(info, "master_link_status:up") {
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return fmt.Errorf("replica did not sync within %v", timeout)
}

// clusterSlotsCovered checks that all 16384 slots are assigned
func clusterSlotsCovered(ctx context.Context, c *redis.Client) (bool, error) {
	info, err := clusterInfo(ctx, c)
	if err != nil {
		return false, err
	}
	slotsOK := info["cluster_slots_ok"]
	return slotsOK == "16384", nil
}

// portForward returns addr for accessing a pod via kubectl port-forward.
// In kind/CI, pods are directly accessible via ClusterIP, so this returns pod IP:port.
// For out-of-cluster access, callers should set up port-forward separately.
func podAddr(ip string, port int) string {
	return net.JoinHostPort(ip, strconv.Itoa(port))
}
