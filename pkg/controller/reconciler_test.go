package controller

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestParseShardIndex(t *testing.T) {
	tests := []struct {
		name        string
		stsName     string
		clusterName string
		want        int32
	}{
		{"valid shard 0", "my-cache-shard-0", "my-cache", 0},
		{"valid shard 5", "my-cache-shard-5", "my-cache", 5},
		{"valid shard 99", "my-cache-shard-99", "my-cache", 99},
		{"wrong prefix", "other-shard-0", "my-cache", -1},
		{"no shard suffix", "my-cache-shard-", "my-cache", -1},
		{"non-numeric suffix", "my-cache-shard-abc", "my-cache", -1},
		{"completely unrelated", "foobar", "my-cache", -1},
		{"empty strings", "", "", -1},
		{"partial match", "my-cache-shard", "my-cache", -1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseShardIndex(tt.stsName, tt.clusterName)
			if got != tt.want {
				t.Errorf("parseShardIndex(%q, %q) = %d, want %d", tt.stsName, tt.clusterName, got, tt.want)
			}
		})
	}
}

func TestIsPodReady(t *testing.T) {
	tests := []struct {
		name string
		pod  *corev1.Pod
		want bool
	}{
		{
			name: "pod ready",
			pod: &corev1.Pod{
				Status: corev1.PodStatus{
					Conditions: []corev1.PodCondition{
						{Type: corev1.PodReady, Status: corev1.ConditionTrue},
					},
				},
			},
			want: true,
		},
		{
			name: "pod not ready",
			pod: &corev1.Pod{
				Status: corev1.PodStatus{
					Conditions: []corev1.PodCondition{
						{Type: corev1.PodReady, Status: corev1.ConditionFalse},
					},
				},
			},
			want: false,
		},
		{
			name: "no conditions",
			pod: &corev1.Pod{
				Status: corev1.PodStatus{},
			},
			want: false,
		},
		{
			name: "other condition only",
			pod: &corev1.Pod{
				Status: corev1.PodStatus{
					Conditions: []corev1.PodCondition{
						{Type: corev1.PodScheduled, Status: corev1.ConditionTrue},
					},
				},
			},
			want: false,
		},
		{
			name: "multiple conditions with ready",
			pod: &corev1.Pod{
				Status: corev1.PodStatus{
					Conditions: []corev1.PodCondition{
						{Type: corev1.PodScheduled, Status: corev1.ConditionTrue},
						{Type: corev1.ContainersReady, Status: corev1.ConditionTrue},
						{Type: corev1.PodReady, Status: corev1.ConditionTrue},
					},
				},
			},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isPodReady(tt.pod)
			if got != tt.want {
				t.Errorf("isPodReady() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestIsPodReadyWithMetadata(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pod-0",
			Namespace: "default",
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			Conditions: []corev1.PodCondition{
				{Type: corev1.PodReady, Status: corev1.ConditionTrue},
			},
		},
	}
	if !isPodReady(pod) {
		t.Error("expected pod to be ready")
	}
}

// TestSlotDistribution verifies the slot assignment math in initCluster
// without needing a real Redis connection.
func TestSlotDistribution(t *testing.T) {
	tests := []struct {
		name        string
		shardCount  int
		expectLast  int32 // last slot of last shard should be 16383
		expectFirst int32 // first slot of first shard should be 0
	}{
		{"3 shards", 3, 16383, 0},
		{"4 shards (exact)", 4, 16383, 0},
		{"5 shards", 5, 16383, 0},
		{"1 shard", 1, 16383, 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			totalSlots := int32(16384)
			perShard := totalSlots / int32(tt.shardCount)

			// Simulate the assignment logic from initCluster
			var allSlots int32
			for i := 0; i < tt.shardCount; i++ {
				start := int32(i) * perShard
				end := start + perShard - 1
				if i == tt.shardCount-1 {
					end = totalSlots - 1
				}

				if i == 0 && start != tt.expectFirst {
					t.Errorf("shard 0 start = %d, want %d", start, tt.expectFirst)
				}
				if i == tt.shardCount-1 && end != tt.expectLast {
					t.Errorf("last shard end = %d, want %d", end, tt.expectLast)
				}

				slotCount := end - start + 1
				allSlots += slotCount
			}

			if allSlots != 16384 {
				t.Errorf("total slots assigned = %d, want 16384", allSlots)
			}
		})
	}
}

// TestSlotDistributionNoOverlap verifies no slot is assigned to two shards
func TestSlotDistributionNoOverlap(t *testing.T) {
	shardCount := int32(7) // odd number, no exact division
	totalSlots := int32(16384)
	perShard := totalSlots / shardCount

	covered := make([]bool, 16384)
	for i := int32(0); i < shardCount; i++ {
		start := i * perShard
		end := start + perShard - 1
		if i == shardCount-1 {
			end = totalSlots - 1
		}
		for s := start; s <= end; s++ {
			if covered[s] {
				t.Fatalf("slot %d assigned to multiple shards", s)
			}
			covered[s] = true
		}
	}

	for s := int32(0); s < 16384; s++ {
		if !covered[s] {
			t.Fatalf("slot %d not assigned to any shard", s)
		}
	}
}
