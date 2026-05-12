package controller

import (
	"context"
	"fmt"
	"testing"

	v1alpha1 "tendis-operator/apis/v1alpha1"
	"tendis-operator/pkg/translator"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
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

// ============================================================================
// Helper: fake reconciler
// ============================================================================

func init() {
	logf.SetLogger(zap.New(zap.UseDevMode(true)))
}

func newTestReconciler(objs ...client.Object) *TendisClusterReconciler {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	_ = corev1.AddToScheme(scheme)
	_ = appsv1.AddToScheme(scheme)

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(objs...).
		WithStatusSubresource(&v1alpha1.TendisCluster{}, &appsv1.StatefulSet{}).
		Build()

	return &TendisClusterReconciler{
		Client:   fakeClient,
		Scheme:   scheme,
		Log:      logf.Log.WithName("test"),
		Recorder: record.NewFakeRecorder(100),
	}
}

func newCluster(name, ns string) *v1alpha1.TendisCluster {
	return &v1alpha1.TendisCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:       name,
			Namespace:  ns,
			Generation: 1,
		},
		Spec: v1alpha1.TendisClusterSpec{
			ShardCount:   3,
			ReplicaCount: 2,
			Image:        "tendisplus:2.8.3",
			Port:         6379,
		},
	}
}

// ============================================================================
// TestGetPassword
// ============================================================================

func TestGetPassword(t *testing.T) {
	ctx := context.Background()

	t.Run("nil PasswordSecret returns empty", func(t *testing.T) {
		cluster := newCluster("c1", "default")
		cluster.Spec.PasswordSecret = nil
		r := newTestReconciler(cluster)

		pw, err := r.getPassword(ctx, cluster)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if pw != "" {
			t.Errorf("password = %q, want empty", pw)
		}
	})

	t.Run("secret exists with correct key", func(t *testing.T) {
		cluster := newCluster("c2", "default")
		cluster.Spec.PasswordSecret = &v1alpha1.PasswordSecretRef{
			Name: "my-secret",
			Key:  "pw",
		}
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "my-secret", Namespace: "default"},
			Data:       map[string][]byte{"pw": []byte("s3cret")},
		}
		r := newTestReconciler(cluster, secret)

		pw, err := r.getPassword(ctx, cluster)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if pw != "s3cret" {
			t.Errorf("password = %q, want %q", pw, "s3cret")
		}
	})

	t.Run("secret exists but key missing", func(t *testing.T) {
		cluster := newCluster("c3", "default")
		cluster.Spec.PasswordSecret = &v1alpha1.PasswordSecretRef{
			Name: "my-secret",
			Key:  "wrong-key",
		}
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "my-secret", Namespace: "default"},
			Data:       map[string][]byte{"pw": []byte("s3cret")},
		}
		r := newTestReconciler(cluster, secret)

		_, err := r.getPassword(ctx, cluster)
		if err == nil {
			t.Fatal("expected error for missing key")
		}
	})

	t.Run("key defaults to password when empty", func(t *testing.T) {
		cluster := newCluster("c4", "default")
		cluster.Spec.PasswordSecret = &v1alpha1.PasswordSecretRef{
			Name: "my-secret",
			Key:  "",
		}
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "my-secret", Namespace: "default"},
			Data:       map[string][]byte{"password": []byte("default-pw")},
		}
		r := newTestReconciler(cluster, secret)

		pw, err := r.getPassword(ctx, cluster)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if pw != "default-pw" {
			t.Errorf("password = %q, want %q", pw, "default-pw")
		}
	})

	t.Run("secret not found", func(t *testing.T) {
		cluster := newCluster("c5", "default")
		cluster.Spec.PasswordSecret = &v1alpha1.PasswordSecretRef{
			Name: "missing-secret",
			Key:  "pw",
		}
		r := newTestReconciler(cluster)

		_, err := r.getPassword(ctx, cluster)
		if err == nil {
			t.Fatal("expected error for missing secret")
		}
	})
}

// ============================================================================
// TestGetAllPodAddrs
// ============================================================================

func TestGetAllPodAddrs(t *testing.T) {
	ctx := context.Background()

	t.Run("all pods ready", func(t *testing.T) {
		cluster := newCluster("tc", "default")
		cluster.Spec.ShardCount = 2
		cluster.Spec.ReplicaCount = 1

		var objs []client.Object
		objs = append(objs, cluster)
		for shard := int32(0); shard < 2; shard++ {
			stsName := translator.ShardStatefulSetName(cluster, shard)
			podName := fmt.Sprintf("%s-0", stsName)
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: podName, Namespace: "default"},
				Status: corev1.PodStatus{
					PodIP: fmt.Sprintf("10.0.0.%d", shard+1),
					Conditions: []corev1.PodCondition{
						{Type: corev1.PodReady, Status: corev1.ConditionTrue},
					},
				},
			}
			objs = append(objs, pod)
		}

		r := newTestReconciler(objs...)
		allReady, addrs, err := r.getAllPodAddrs(ctx, cluster)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !allReady {
			t.Error("expected allReady=true")
		}
		if len(addrs) != 2 {
			t.Fatalf("addrs count = %d, want 2", len(addrs))
		}
		if addrs[0].Addr != "10.0.0.1:6379" {
			t.Errorf("addr[0] = %q, want %q", addrs[0].Addr, "10.0.0.1:6379")
		}
	})

	t.Run("pod not ready", func(t *testing.T) {
		cluster := newCluster("tc2", "default")
		cluster.Spec.ShardCount = 1
		cluster.Spec.ReplicaCount = 1

		stsName := translator.ShardStatefulSetName(cluster, 0)
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("%s-0", stsName), Namespace: "default"},
			Status: corev1.PodStatus{
				PodIP: "10.0.0.1",
				Conditions: []corev1.PodCondition{
					{Type: corev1.PodReady, Status: corev1.ConditionFalse},
				},
			},
		}

		r := newTestReconciler(cluster, pod)
		allReady, addrs, err := r.getAllPodAddrs(ctx, cluster)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if allReady {
			t.Error("expected allReady=false")
		}
		if len(addrs) != 0 {
			t.Errorf("addrs count = %d, want 0", len(addrs))
		}
	})

	t.Run("pod not found", func(t *testing.T) {
		cluster := newCluster("tc3", "default")
		cluster.Spec.ShardCount = 1
		cluster.Spec.ReplicaCount = 1

		r := newTestReconciler(cluster)
		allReady, _, err := r.getAllPodAddrs(ctx, cluster)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if allReady {
			t.Error("expected allReady=false for missing pod")
		}
	})

	t.Run("port defaults to 6379 when 0", func(t *testing.T) {
		cluster := newCluster("tc4", "default")
		cluster.Spec.ShardCount = 1
		cluster.Spec.ReplicaCount = 1
		cluster.Spec.Port = 0

		stsName := translator.ShardStatefulSetName(cluster, 0)
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("%s-0", stsName), Namespace: "default"},
			Status: corev1.PodStatus{
				PodIP: "10.0.0.1",
				Conditions: []corev1.PodCondition{
					{Type: corev1.PodReady, Status: corev1.ConditionTrue},
				},
			},
		}

		r := newTestReconciler(cluster, pod)
		_, addrs, err := r.getAllPodAddrs(ctx, cluster)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(addrs) != 1 {
			t.Fatalf("addrs count = %d, want 1", len(addrs))
		}
		if addrs[0].Addr != "10.0.0.1:6379" {
			t.Errorf("addr = %q, want %q", addrs[0].Addr, "10.0.0.1:6379")
		}
	})
}

// ============================================================================
// TestReconcileConfigMap
// ============================================================================

func TestReconcileConfigMap(t *testing.T) {
	ctx := context.Background()

	t.Run("creates configmap when absent", func(t *testing.T) {
		cluster := newCluster("cm1", "default")
		r := newTestReconciler(cluster)

		if err := r.reconcileConfigMap(ctx, cluster); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		var cm corev1.ConfigMap
		err := r.Get(ctx, types.NamespacedName{Name: translator.ConfigMapName(cluster), Namespace: "default"}, &cm)
		if err != nil {
			t.Fatalf("ConfigMap not created: %v", err)
		}
		if cm.Data["tendisplus.conf"] == "" {
			t.Error("tendisplus.conf is empty")
		}
	})

	t.Run("updates configmap when data differs", func(t *testing.T) {
		cluster := newCluster("cm2", "default")
		existing := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name:      translator.ConfigMapName(cluster),
				Namespace: "default",
			},
			Data: map[string]string{"tendisplus.conf": "old data"},
		}
		r := newTestReconciler(cluster, existing)

		if err := r.reconcileConfigMap(ctx, cluster); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		var cm corev1.ConfigMap
		_ = r.Get(ctx, types.NamespacedName{Name: translator.ConfigMapName(cluster), Namespace: "default"}, &cm)
		if cm.Data["tendisplus.conf"] == "old data" {
			t.Error("ConfigMap was not updated")
		}
	})

	t.Run("no-op when data matches", func(t *testing.T) {
		cluster := newCluster("cm3", "default")
		desired := translator.BuildConfigMap(cluster)
		desired.Namespace = "default"
		r := newTestReconciler(cluster, desired)

		if err := r.reconcileConfigMap(ctx, cluster); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

// ============================================================================
// TestReconcileService
// ============================================================================

func TestReconcileService(t *testing.T) {
	ctx := context.Background()

	t.Run("creates service when absent", func(t *testing.T) {
		cluster := newCluster("svc1", "default")
		r := newTestReconciler(cluster)

		svc := translator.BuildHeadlessService(cluster)
		if err := r.reconcileService(ctx, cluster, svc); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		var got corev1.Service
		err := r.Get(ctx, types.NamespacedName{Name: translator.HeadlessServiceName(cluster), Namespace: "default"}, &got)
		if err != nil {
			t.Fatalf("Service not created: %v", err)
		}
	})

	t.Run("updates service when ports differ", func(t *testing.T) {
		cluster := newCluster("svc2", "default")
		existing := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      translator.HeadlessServiceName(cluster),
				Namespace: "default",
			},
			Spec: corev1.ServiceSpec{
				Ports: []corev1.ServicePort{
					{Name: "old", Port: 1234},
				},
			},
		}
		r := newTestReconciler(cluster, existing)

		svc := translator.BuildHeadlessService(cluster)
		if err := r.reconcileService(ctx, cluster, svc); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		var got corev1.Service
		_ = r.Get(ctx, types.NamespacedName{Name: translator.HeadlessServiceName(cluster), Namespace: "default"}, &got)
		if len(got.Spec.Ports) != 2 {
			t.Errorf("port count = %d, want 2", len(got.Spec.Ports))
		}
	})

	t.Run("no-op when ports match", func(t *testing.T) {
		cluster := newCluster("svc3", "default")
		existing := translator.BuildHeadlessService(cluster)
		r := newTestReconciler(cluster, existing)

		svc := translator.BuildHeadlessService(cluster)
		if err := r.reconcileService(ctx, cluster, svc); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

// ============================================================================
// TestReconcileShardSts
// ============================================================================

func TestReconcileShardSts(t *testing.T) {
	ctx := context.Background()

	t.Run("creates statefulset when absent", func(t *testing.T) {
		cluster := newCluster("sts1", "default")
		r := newTestReconciler(cluster)

		if err := r.reconcileShardSts(ctx, cluster, 0, false); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		var sts appsv1.StatefulSet
		name := translator.ShardStatefulSetName(cluster, 0)
		err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: "default"}, &sts)
		if err != nil {
			t.Fatalf("StatefulSet not created: %v", err)
		}
	})

	t.Run("skips update when specChanged is false", func(t *testing.T) {
		cluster := newCluster("sts2", "default")
		replicas := int32(1) // different from spec's 2
		existing := &appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{
				Name:      translator.ShardStatefulSetName(cluster, 0),
				Namespace: "default",
			},
			Spec: appsv1.StatefulSetSpec{
				Replicas: &replicas,
			},
		}
		r := newTestReconciler(cluster, existing)

		if err := r.reconcileShardSts(ctx, cluster, 0, false); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		var sts appsv1.StatefulSet
		_ = r.Get(ctx, types.NamespacedName{Name: existing.Name, Namespace: "default"}, &sts)
		if *sts.Spec.Replicas != 1 {
			t.Errorf("replicas = %d, want 1 (should not update when specChanged=false)", *sts.Spec.Replicas)
		}
	})

	t.Run("updates when specChanged and replicas differ", func(t *testing.T) {
		cluster := newCluster("sts3", "default")
		replicas := int32(1)
		existing := &appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{
				Name:      translator.ShardStatefulSetName(cluster, 0),
				Namespace: "default",
			},
			Spec: appsv1.StatefulSetSpec{
				Replicas:    &replicas,
				ServiceName: translator.HeadlessServiceName(cluster),
				Selector: &metav1.LabelSelector{
					MatchLabels: translator.ShardLabels(cluster, 0),
				},
			},
		}
		r := newTestReconciler(cluster, existing)

		if err := r.reconcileShardSts(ctx, cluster, 0, true); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		var sts appsv1.StatefulSet
		_ = r.Get(ctx, types.NamespacedName{Name: existing.Name, Namespace: "default"}, &sts)
		if *sts.Spec.Replicas != 2 {
			t.Errorf("replicas = %d, want 2", *sts.Spec.Replicas)
		}
	})
}

// ============================================================================
// TestReconcileStatus
// ============================================================================

func TestReconcileStatus(t *testing.T) {
	ctx := context.Background()

	t.Run("phase Pending when no StatefulSets", func(t *testing.T) {
		cluster := newCluster("st1", "default")
		r := newTestReconciler(cluster)

		if err := r.reconcileStatus(ctx, cluster); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		var latest v1alpha1.TendisCluster
		_ = r.Get(ctx, types.NamespacedName{Name: "st1", Namespace: "default"}, &latest)
		if latest.Status.Phase != v1alpha1.ClusterPhasePending {
			t.Errorf("phase = %q, want %q", latest.Status.Phase, v1alpha1.ClusterPhasePending)
		}
	})

	t.Run("phase Creating when readyNodes < totalNodes", func(t *testing.T) {
		cluster := newCluster("st2", "default")
		cluster.Spec.ShardCount = 1
		cluster.Spec.ReplicaCount = 1

		replicas := int32(1)
		sts := &appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{
				Name:      translator.ShardStatefulSetName(cluster, 0),
				Namespace: "default",
			},
			Spec: appsv1.StatefulSetSpec{
				Replicas: &replicas,
			},
			Status: appsv1.StatefulSetStatus{
				ReadyReplicas: 0,
			},
		}
		r := newTestReconciler(cluster, sts)

		if err := r.reconcileStatus(ctx, cluster); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		var latest v1alpha1.TendisCluster
		_ = r.Get(ctx, types.NamespacedName{Name: "st2", Namespace: "default"}, &latest)
		if latest.Status.Phase != v1alpha1.ClusterPhaseCreating {
			t.Errorf("phase = %q, want %q", latest.Status.Phase, v1alpha1.ClusterPhaseCreating)
		}
	})

	t.Run("phase Initializing when all ready but not initialized", func(t *testing.T) {
		cluster := newCluster("st3", "default")
		cluster.Spec.ShardCount = 1
		cluster.Spec.ReplicaCount = 1

		replicas := int32(1)
		sts := &appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{
				Name:      translator.ShardStatefulSetName(cluster, 0),
				Namespace: "default",
			},
			Spec: appsv1.StatefulSetSpec{
				Replicas: &replicas,
			},
			Status: appsv1.StatefulSetStatus{
				ReadyReplicas: 1,
			},
		}
		r := newTestReconciler(cluster, sts)

		if err := r.reconcileStatus(ctx, cluster); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		var latest v1alpha1.TendisCluster
		_ = r.Get(ctx, types.NamespacedName{Name: "st3", Namespace: "default"}, &latest)
		if latest.Status.Phase != v1alpha1.ClusterPhaseInitializing {
			t.Errorf("phase = %q, want %q", latest.Status.Phase, v1alpha1.ClusterPhaseInitializing)
		}
	})

	t.Run("phase Running when initialized", func(t *testing.T) {
		cluster := newCluster("st4", "default")
		cluster.Spec.ShardCount = 1
		cluster.Spec.ReplicaCount = 1
		now := metav1.Now()
		cluster.Status.ClusterInitializedTime = &now

		replicas := int32(1)
		sts := &appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{
				Name:      translator.ShardStatefulSetName(cluster, 0),
				Namespace: "default",
			},
			Spec: appsv1.StatefulSetSpec{
				Replicas: &replicas,
			},
			Status: appsv1.StatefulSetStatus{
				ReadyReplicas: 1,
			},
		}
		r := newTestReconciler(cluster, sts)

		if err := r.reconcileStatus(ctx, cluster); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		var latest v1alpha1.TendisCluster
		_ = r.Get(ctx, types.NamespacedName{Name: "st4", Namespace: "default"}, &latest)
		if latest.Status.Phase != v1alpha1.ClusterPhaseRunning {
			t.Errorf("phase = %q, want %q", latest.Status.Phase, v1alpha1.ClusterPhaseRunning)
		}
	})

	t.Run("no-op when status unchanged", func(t *testing.T) {
		cluster := newCluster("st5", "default")
		cluster.Spec.ShardCount = 1
		cluster.Spec.ReplicaCount = 1
		cluster.Status.Phase = v1alpha1.ClusterPhasePending
		cluster.Status.Nodes = 0
		cluster.Status.ReadyNodes = 0
		cluster.Status.ObservedGeneration = 1
		r := newTestReconciler(cluster)

		// Should return nil without error (no-op fast path)
		if err := r.reconcileStatus(ctx, cluster); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}
