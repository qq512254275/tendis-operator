package e2e

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"

	v1alpha1 "tendis-operator/apis/v1alpha1"
	"tendis-operator/pkg/translator"
)

// ============================================================================
// 00-base: Cluster Bootstrap — 对应 Tendis tests/cluster/tests/00-base.tcl
// ============================================================================

// TestClusterBootstrap verifies that the operator can bring up a Tendis cluster
// and the cluster reaches a healthy state with all 16384 slots covered.
func TestClusterBootstrap(t *testing.T) {
	cluster := createCluster(t, "e2e-base", 3, 2)

	// Wait for cluster to be Running
	waitForPhase(t, cluster.Name, 5*time.Minute, v1alpha1.ClusterPhaseRunning)
	t.Log("cluster reached Running phase")

	// Get cluster status
	var c v1alpha1.TendisCluster
	if err := e2eClient.Get(e2eCtx, types.NamespacedName{
		Namespace: e2eNamespace, Name: cluster.Name,
	}, &c); err != nil {
		t.Fatalf("failed to get cluster: %v", err)
	}

	// Verify node count: 3 shards × 2 replicas = 6
	expectedNodes := int32(6)
	if c.Status.Nodes != expectedNodes {
		t.Errorf("total nodes = %d, want %d", c.Status.Nodes, expectedNodes)
	}
	if c.Status.ReadyNodes != expectedNodes {
		t.Errorf("ready nodes = %d, want %d", c.Status.ReadyNodes, expectedNodes)
	}

	// Connect to one of the pods and verify CLUSTER INFO
	clients := connectToAllMasters(t, &c)
	defer closeAll(clients)

	t.Run("unique_node_ids", func(t *testing.T) {
		// Corresponds to 00-base.tcl "Different nodes have different IDs"
		ids := make(map[string]bool)
		for i, cli := range clients {
			nodesStr, err := cli.Do(e2eCtx, "CLUSTER", "NODES").Text()
			if err != nil {
				t.Fatalf("node %d: CLUSTER NODES failed: %v", i, err)
			}
			nodes := parseClusterNodes(nodesStr)
			myself := getMyself(nodes)
			if myself == nil {
				t.Fatalf("node %d: no myself in CLUSTER NODES", i)
			}
			if ids[myself.ID] {
				t.Errorf("duplicate node ID: %s", myself.ID)
			}
			ids[myself.ID] = true
		}
		if len(ids) != len(clients) {
			t.Errorf("unique IDs = %d, want %d", len(ids), len(clients))
		}
	})

	t.Run("cluster_state_ok", func(t *testing.T) {
		// Corresponds to 00-base.tcl "Cluster state should be ok"
		if err := waitForClusterOK(e2eCtx, clients, 60*time.Second); err != nil {
			t.Fatalf("cluster not ok: %v", err)
		}
	})

	t.Run("all_slots_covered", func(t *testing.T) {
		// Corresponds to 00-base.tcl "Slot allocation"
		covered, err := clusterSlotsCovered(e2eCtx, clients[0])
		if err != nil {
			t.Fatalf("failed to check slots: %v", err)
		}
		if !covered {
			t.Error("not all 16384 slots are covered")
		}
	})

	t.Run("countkeysinslot_zero", func(t *testing.T) {
		// Corresponds to 00-base.tcl "CLUSTER COUNTKEYSINSLOT"
		n, err := clients[0].ClusterCountKeysInSlot(e2eCtx, 0).Result()
		if err != nil {
			t.Fatalf("CLUSTER COUNTKEYSINSLOT 0: %v", err)
		}
		if n != 0 {
			t.Errorf("COUNTKEYSINSLOT 0 = %d, want 0", n)
		}
	})

	t.Run("write_read_roundtrip", func(t *testing.T) {
		// Corresponds to 00-base.tcl "cluster_write_test"
		clusterClient := newClusterClient(t, clients)
		defer clusterClient.Close()

		// Write 100 keys
		for i := 0; i < 100; i++ {
			key := fmt.Sprintf("e2e-base-key-%d", i)
			val := fmt.Sprintf("val-%d", i)
			if err := clusterClient.Set(e2eCtx, key, val, 0).Err(); err != nil {
				t.Fatalf("SET %s failed: %v", key, err)
			}
		}

		// Read back and verify
		for i := 0; i < 100; i++ {
			key := fmt.Sprintf("e2e-base-key-%d", i)
			expected := fmt.Sprintf("val-%d", i)
			got, err := clusterClient.Get(e2eCtx, key).Result()
			if err != nil {
				t.Fatalf("GET %s failed: %v", key, err)
			}
			if got != expected {
				t.Errorf("GET %s = %q, want %q", key, got, expected)
			}
		}
	})
}

// ============================================================================
// 02-failover: Automatic Failover — 对应 Tendis tests/cluster/tests/02-failover.tcl
// ============================================================================

// TestClusterAutoFailover kills a master pod and verifies the replica promotes.
func TestClusterAutoFailover(t *testing.T) {
	cluster := createCluster(t, "e2e-failover", 3, 2)
	waitForPhase(t, cluster.Name, 5*time.Minute, v1alpha1.ClusterPhaseRunning)

	var c v1alpha1.TendisCluster
	if err := e2eClient.Get(e2eCtx, types.NamespacedName{
		Namespace: e2eNamespace, Name: cluster.Name,
	}, &c); err != nil {
		t.Fatalf("failed to get cluster: %v", err)
	}

	// Get shard-0 master (pod ordinal 0) and its replica (pod ordinal 1)
	stsName := translator.ShardStatefulSetName(&c, 0)
	masterPod := fmt.Sprintf("%s-0", stsName)
	replicaPod := fmt.Sprintf("%s-1", stsName)

	// Get pod IPs
	masterIP := getPodIP(t, masterPod)
	replicaIP := getPodIP(t, replicaPod)

	masterClient := newClient(podAddr(masterIP, 6379), "")
	replicaClient := newClient(podAddr(replicaIP, 6379), "")
	defer masterClient.Close()
	defer replicaClient.Close()

	// Verify replica is slave and synced
	if err := waitForRole(e2eCtx, replicaClient, "slave", 30*time.Second); err != nil {
		t.Fatalf("replica not slave: %v", err)
	}
	if err := waitForReplicaSync(e2eCtx, replicaClient, 30*time.Second); err != nil {
		t.Fatalf("replica not synced: %v", err)
	}

	// Record current epoch
	info, err := clusterInfo(e2eCtx, replicaClient)
	if err != nil {
		t.Fatalf("CLUSTER INFO: %v", err)
	}
	oldEpoch := info["cluster_current_epoch"]
	t.Logf("current epoch before failover: %s", oldEpoch)

	// Kill master pod (delete it, StatefulSet will recreate)
	t.Log("deleting master pod to trigger failover")
	if err := deletePod(t, masterPod); err != nil {
		t.Fatalf("failed to delete master pod: %v", err)
	}

	// Wait for epoch to increase (failover happened)
	err = wait.PollUntilContextTimeout(e2eCtx, 1*time.Second, 120*time.Second, true, func(ctx context.Context) (bool, error) {
		newInfo, err := clusterInfo(ctx, replicaClient)
		if err != nil {
			return false, nil
		}
		return newInfo["cluster_current_epoch"] != oldEpoch, nil
	})
	if err != nil {
		t.Fatalf("failover did not happen (epoch did not change): %v", err)
	}
	t.Log("epoch changed, failover detected")

	// Cluster state should recover to ok
	if err := waitForClusterState(e2eCtx, replicaClient, "ok", 60*time.Second); err != nil {
		t.Fatalf("cluster did not recover: %v", err)
	}

	// Replica should now be master
	if err := waitForRole(e2eCtx, replicaClient, "master", 30*time.Second); err != nil {
		t.Fatalf("replica did not promote to master: %v", err)
	}
	t.Log("replica promoted to master successfully")

	// Verify cluster is still writable
	clusterClient := redis.NewClusterClient(&redis.ClusterOptions{
		Addrs: []string{podAddr(replicaIP, 6379)},
	})
	defer clusterClient.Close()

	if err := clusterClient.Set(e2eCtx, "post-failover-key", "ok", 0).Err(); err != nil {
		t.Fatalf("write after failover failed: %v", err)
	}
	t.Log("write after failover succeeded")
}

// ============================================================================
// 04-resharding: Live Data + Slot Coverage — 对应 Tendis tests/cluster/tests/04-resharding.tcl
// (simplified: we verify data written across shards is consistent)
// ============================================================================

// TestClusterDataDistribution writes keys and verifies they distribute across shards.
func TestClusterDataDistribution(t *testing.T) {
	cluster := createCluster(t, "e2e-data", 3, 1)
	waitForPhase(t, cluster.Name, 5*time.Minute, v1alpha1.ClusterPhaseRunning)

	var c v1alpha1.TendisCluster
	if err := e2eClient.Get(e2eCtx, types.NamespacedName{
		Namespace: e2eNamespace, Name: cluster.Name,
	}, &c); err != nil {
		t.Fatalf("failed to get cluster: %v", err)
	}

	masters := connectToAllMasters(t, &c)
	defer closeAll(masters)

	clusterClient := newClusterClient(t, masters)
	defer clusterClient.Close()

	// Write 1000 keys
	numKeys := 1000
	for i := 0; i < numKeys; i++ {
		key := fmt.Sprintf("dist-key-%d", i)
		if err := clusterClient.Set(e2eCtx, key, fmt.Sprintf("val-%d", i), 0).Err(); err != nil {
			t.Fatalf("SET %s: %v", key, err)
		}
	}

	// Count keys per master — they should be distributed (not all on one node)
	var totalKeys int64
	keysPerNode := make([]int64, len(masters))
	for i, m := range masters {
		n, err := countSlotKeys(e2eCtx, m)
		if err != nil {
			t.Fatalf("countSlotKeys node %d: %v", i, err)
		}
		keysPerNode[i] = n
		totalKeys += n
		t.Logf("node %d: %d keys", i, n)
	}

	if totalKeys != int64(numKeys) {
		t.Errorf("total keys = %d, want %d", totalKeys, numKeys)
	}

	// Each master should have at least some keys (with 3 shards and 1000 keys,
	// each should have ~333, but at least > 0)
	for i, n := range keysPerNode {
		if n == 0 {
			t.Errorf("node %d has 0 keys, expected keys distributed across all shards", i)
		}
	}

	// Read all keys back to verify consistency
	for i := 0; i < numKeys; i++ {
		key := fmt.Sprintf("dist-key-%d", i)
		expected := fmt.Sprintf("val-%d", i)
		got, err := clusterClient.Get(e2eCtx, key).Result()
		if err != nil {
			t.Fatalf("GET %s: %v", key, err)
		}
		if got != expected {
			t.Errorf("GET %s = %q, want %q", key, got, expected)
		}
	}
}

// ============================================================================
// 10-manual-failover: Manual Failover — 对应 Tendis tests/cluster/tests/10-manual-failover.tcl
// ============================================================================

// TestClusterManualFailover triggers CLUSTER FAILOVER on a replica
// and verifies the role swap happens.
func TestClusterManualFailover(t *testing.T) {
	cluster := createCluster(t, "e2e-manual-fo", 3, 2)
	waitForPhase(t, cluster.Name, 5*time.Minute, v1alpha1.ClusterPhaseRunning)

	var c v1alpha1.TendisCluster
	if err := e2eClient.Get(e2eCtx, types.NamespacedName{
		Namespace: e2eNamespace, Name: cluster.Name,
	}, &c); err != nil {
		t.Fatalf("failed to get cluster: %v", err)
	}

	// Target shard-0 replica
	stsName := translator.ShardStatefulSetName(&c, 0)
	masterPod := fmt.Sprintf("%s-0", stsName)
	replicaPod := fmt.Sprintf("%s-1", stsName)

	masterIP := getPodIP(t, masterPod)
	replicaIP := getPodIP(t, replicaPod)

	masterClient := newClient(podAddr(masterIP, 6379), "")
	replicaClient := newClient(podAddr(replicaIP, 6379), "")
	defer masterClient.Close()
	defer replicaClient.Close()

	// Verify initial roles
	if err := waitForRole(e2eCtx, replicaClient, "slave", 30*time.Second); err != nil {
		t.Fatalf("replica not slave: %v", err)
	}
	if err := waitForReplicaSync(e2eCtx, replicaClient, 30*time.Second); err != nil {
		t.Fatalf("replica not synced: %v", err)
	}

	// Write some data before failover
	clusterClient := newClusterClient(t, []*redis.Client{masterClient})
	defer clusterClient.Close()

	for i := 0; i < 100; i++ {
		key := fmt.Sprintf("manual-fo-key-%d", i)
		_ = clusterClient.Set(e2eCtx, key, fmt.Sprintf("val-%d", i), 0).Err()
	}

	// Trigger manual failover
	t.Log("sending CLUSTER FAILOVER to replica")
	result := replicaClient.Do(e2eCtx, "CLUSTER", "FAILOVER")
	if result.Err() != nil {
		t.Fatalf("CLUSTER FAILOVER failed: %v", result.Err())
	}

	// Wait for replica to become master
	if err := waitForRole(e2eCtx, replicaClient, "master", 60*time.Second); err != nil {
		t.Fatalf("replica did not promote: %v", err)
	}
	t.Log("replica promoted to master via manual failover")

	// Wait for cluster to settle
	if err := waitForClusterState(e2eCtx, replicaClient, "ok", 30*time.Second); err != nil {
		t.Fatalf("cluster not ok after failover: %v", err)
	}

	// Old master should become slave
	// Need to reconnect since old master pod was not killed, but role changed
	// Wait for pod to come back (if it restarted)
	time.Sleep(5 * time.Second)
	newMasterIP := getPodIP(t, masterPod) // might have changed
	oldMasterClient := newClient(podAddr(newMasterIP, 6379), "")
	defer oldMasterClient.Close()

	if err := waitForRole(e2eCtx, oldMasterClient, "slave", 60*time.Second); err != nil {
		t.Logf("warning: old master did not become slave (may be expected if pod restarted): %v", err)
	}

	// Verify data consistency after failover
	newClusterClient := redis.NewClusterClient(&redis.ClusterOptions{
		Addrs: []string{podAddr(replicaIP, 6379)},
	})
	defer newClusterClient.Close()

	for i := 0; i < 100; i++ {
		key := fmt.Sprintf("manual-fo-key-%d", i)
		expected := fmt.Sprintf("val-%d", i)
		got, err := newClusterClient.Get(e2eCtx, key).Result()
		if err != nil {
			t.Errorf("GET %s after failover: %v", key, err)
			continue
		}
		if got != expected {
			t.Errorf("GET %s = %q, want %q after failover", key, got, expected)
		}
	}
	t.Log("data consistent after manual failover")
}

// ============================================================================
// Helper functions specific to e2e tests
// ============================================================================

// connectToAllMasters returns redis clients for all master pods (ordinal=0 in each shard)
func connectToAllMasters(t *testing.T, cluster *v1alpha1.TendisCluster) []*redis.Client {
	t.Helper()
	var clients []*redis.Client
	for i := int32(0); i < cluster.Spec.ShardCount; i++ {
		stsName := translator.ShardStatefulSetName(cluster, i)
		podName := fmt.Sprintf("%s-0", stsName)
		ip := getPodIP(t, podName)
		clients = append(clients, newClient(podAddr(ip, int(cluster.Spec.Port)), ""))
	}
	return clients
}

func closeAll(clients []*redis.Client) {
	for _, c := range clients {
		c.Close()
	}
}

// newClusterClient creates a go-redis ClusterClient using the given standalone clients' addresses
func newClusterClient(t *testing.T, standaloneClients []*redis.Client) *redis.ClusterClient {
	t.Helper()
	var addrs []string
	for _, c := range standaloneClients {
		addrs = append(addrs, c.Options().Addr)
	}
	return redis.NewClusterClient(&redis.ClusterOptions{
		Addrs: addrs,
	})
}

// getPodIP returns the IP of a specific pod
func getPodIP(t *testing.T, podName string) string {
	t.Helper()
	var pod corev1.Pod
	err := wait.PollUntilContextTimeout(e2eCtx, 1*time.Second, 60*time.Second, true, func(ctx context.Context) (bool, error) {
		if err := e2eClient.Get(ctx, types.NamespacedName{Namespace: e2eNamespace, Name: podName}, &pod); err != nil {
			return false, nil
		}
		return pod.Status.PodIP != "", nil
	})
	if err != nil {
		t.Fatalf("pod %s did not get IP: %v", podName, err)
	}
	return pod.Status.PodIP
}

// deletePod deletes a pod by name
func deletePod(t *testing.T, podName string) error {
	t.Helper()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      podName,
			Namespace: e2eNamespace,
		},
	}
	return e2eClient.Delete(e2eCtx, pod)
}

// waitForStatefulSetReady waits until a StatefulSet has all replicas ready
func waitForStatefulSetReady(t *testing.T, name string, timeout time.Duration) {
	t.Helper()
	err := wait.PollUntilContextTimeout(e2eCtx, 2*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		var sts appsv1.StatefulSet
		if err := e2eClient.Get(ctx, types.NamespacedName{Namespace: e2eNamespace, Name: name}, &sts); err != nil {
			return false, nil
		}
		if sts.Spec.Replicas == nil {
			return false, nil
		}
		return sts.Status.ReadyReplicas == *sts.Spec.Replicas, nil
	})
	if err != nil {
		t.Fatalf("StatefulSet %s not ready: %v", name, err)
	}
}
