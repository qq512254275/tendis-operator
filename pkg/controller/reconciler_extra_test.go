package controller

import (
	"context"
	"errors"
	"testing"

	v1alpha1 "tendis-operator/apis/v1alpha1"
	"tendis-operator/pkg/redisclient"
	"tendis-operator/pkg/translator"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
)

func newClusterWithStorage(name, ns string, keep bool) *v1alpha1.TendisCluster {
	c := newCluster(name, ns)
	c.Spec.Storage = &v1alpha1.TendisStorage{
		Size:            resource.MustParse("1Gi"),
		KeepAfterDelete: keep,
	}
	return c
}

func newTestReconcilerFull(objs ...client.Object) *TendisClusterReconciler {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	_ = corev1.AddToScheme(scheme)
	_ = appsv1.AddToScheme(scheme)
	_ = policyv1.AddToScheme(scheme)

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(objs...).
		WithStatusSubresource(&v1alpha1.TendisCluster{}, &appsv1.StatefulSet{}).
		Build()

	return &TendisClusterReconciler{
		Client:   fakeClient,
		Scheme:   scheme,
		Log:      logf.Log.WithName("test"),
		Recorder: record.NewFakeRecorder(200),
	}
}

// ============================================================================
// Finalizer / deletion
// ============================================================================

func TestHandleDeletionRemovesFinalizerAndPVCs(t *testing.T) {
	ctx := context.Background()
	cluster := newClusterWithStorage("dc1", "default", false)
	now := metav1.Now()
	cluster.DeletionTimestamp = &now
	cluster.Finalizers = []string{v1alpha1.TendisClusterFinalizer}

	pvcA := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:       translator.PVCName(cluster, 0, 0),
			Namespace:  "default",
			Labels:     map[string]string{translator.LabelClusterName: cluster.Name, translator.LabelShardIndex: "0"},
			Finalizers: []string{"kubernetes.io/pvc-protection"},
		},
	}
	pvcOther := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "unrelated",
			Namespace: "default",
			Labels:    map[string]string{"foo": "bar"},
		},
	}

	r := newTestReconcilerFull(cluster, pvcA, pvcOther)
	if _, err := r.handleDeletion(ctx, cluster); err != nil {
		t.Fatalf("handleDeletion: %v", err)
	}

	// cluster 已被 Update 去掉 finalizer
	var got v1alpha1.TendisCluster
	_ = r.Get(ctx, types.NamespacedName{Name: "dc1", Namespace: "default"}, &got)
	for _, f := range got.Finalizers {
		if f == v1alpha1.TendisClusterFinalizer {
			t.Fatal("finalizer should be removed")
		}
	}

	// 关联 PVC 被标记删除；无关 PVC 仍存在
	var pvc corev1.PersistentVolumeClaim
	err := r.Get(ctx, types.NamespacedName{Name: pvcA.Name, Namespace: "default"}, &pvc)
	if err == nil && pvc.DeletionTimestamp.IsZero() {
		t.Error("related PVC should be deleted or have DeletionTimestamp set")
	}
	var other corev1.PersistentVolumeClaim
	if err := r.Get(ctx, types.NamespacedName{Name: "unrelated", Namespace: "default"}, &other); err != nil {
		t.Errorf("unrelated PVC should survive: %v", err)
	}
}

func TestHandleDeletionKeepAfterDelete(t *testing.T) {
	ctx := context.Background()
	cluster := newClusterWithStorage("dc2", "default", true)
	now := metav1.Now()
	cluster.DeletionTimestamp = &now
	cluster.Finalizers = []string{v1alpha1.TendisClusterFinalizer}

	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      translator.PVCName(cluster, 0, 0),
			Namespace: "default",
			Labels:    map[string]string{translator.LabelClusterName: cluster.Name},
		},
	}

	r := newTestReconcilerFull(cluster, pvc)
	if _, err := r.handleDeletion(ctx, cluster); err != nil {
		t.Fatalf("handleDeletion: %v", err)
	}
	var got corev1.PersistentVolumeClaim
	if err := r.Get(ctx, types.NamespacedName{Name: pvc.Name, Namespace: "default"}, &got); err != nil {
		t.Errorf("PVC should be kept when KeepAfterDelete=true, got err=%v", err)
	}
}

// ============================================================================
// cleanupExcessShards
// ============================================================================

func TestCleanupExcessShardsDeletesPVCs(t *testing.T) {
	ctx := context.Background()
	cluster := newCluster("ce1", "default")
	cluster.Spec.ShardCount = 2 // shards 0 & 1 kept

	trueVal := true
	owner := metav1.OwnerReference{
		APIVersion: v1alpha1.SchemeGroupVersion.String(),
		Kind:       "TendisCluster",
		Name:       cluster.Name,
		UID:        cluster.UID,
		Controller: &trueVal,
	}

	// shard 2 超出，应被删
	excessSts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:            translator.ShardStatefulSetName(cluster, 2),
			Namespace:       "default",
			Labels:          map[string]string{translator.LabelClusterName: cluster.Name},
			OwnerReferences: []metav1.OwnerReference{owner},
		},
	}
	excessPVC := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      translator.PVCName(cluster, 2, 0),
			Namespace: "default",
			Labels: map[string]string{
				translator.LabelClusterName: cluster.Name,
				translator.LabelShardIndex:  "2",
			},
		},
	}
	// shard 0 保留
	keepSts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:            translator.ShardStatefulSetName(cluster, 0),
			Namespace:       "default",
			Labels:          map[string]string{translator.LabelClusterName: cluster.Name},
			OwnerReferences: []metav1.OwnerReference{owner},
		},
	}

	r := newTestReconcilerFull(cluster, excessSts, excessPVC, keepSts)
	if err := r.cleanupExcessShards(ctx, cluster); err != nil {
		t.Fatalf("cleanupExcessShards: %v", err)
	}

	if err := r.Get(ctx, types.NamespacedName{Name: excessSts.Name, Namespace: "default"}, &appsv1.StatefulSet{}); err == nil {
		t.Error("excess StatefulSet should be deleted")
	}
	if err := r.Get(ctx, types.NamespacedName{Name: excessPVC.Name, Namespace: "default"}, &corev1.PersistentVolumeClaim{}); err == nil {
		t.Error("excess shard PVC should be deleted")
	}
	if err := r.Get(ctx, types.NamespacedName{Name: keepSts.Name, Namespace: "default"}, &appsv1.StatefulSet{}); err != nil {
		t.Errorf("kept shard should survive: %v", err)
	}
}

// ============================================================================
// reconcileService - selector / type drift
// ============================================================================

func TestReconcileServiceDetectsSelectorDrift(t *testing.T) {
	ctx := context.Background()
	cluster := newCluster("svcdrift", "default")
	desired := translator.BuildHeadlessService(cluster)

	existing := desired.DeepCopy()
	existing.Spec.Selector = map[string]string{"wrong": "selector"}

	r := newTestReconcilerFull(cluster, existing)
	if err := r.reconcileService(ctx, cluster, translator.BuildHeadlessService(cluster)); err != nil {
		t.Fatalf("reconcileService: %v", err)
	}
	var got corev1.Service
	_ = r.Get(ctx, types.NamespacedName{Name: existing.Name, Namespace: "default"}, &got)
	if got.Spec.Selector[translator.LabelClusterName] != cluster.Name {
		t.Errorf("selector not corrected: %v", got.Spec.Selector)
	}
}

// ============================================================================
// PodDisruptionBudget
// ============================================================================

func TestReconcilePDBCreatesAndSkipsWhenSingleReplica(t *testing.T) {
	ctx := context.Background()

	t.Run("creates PDBs when ReplicaCount>=2", func(t *testing.T) {
		cluster := newCluster("pdb1", "default")
		cluster.Spec.ShardCount = 2
		cluster.Spec.ReplicaCount = 2

		r := newTestReconcilerFull(cluster)
		if err := r.reconcilePodDisruptionBudgets(ctx, cluster); err != nil {
			t.Fatalf("reconcilePDBs: %v", err)
		}
		var list policyv1.PodDisruptionBudgetList
		_ = r.List(ctx, &list, client.InNamespace("default"))
		if len(list.Items) != 2 {
			t.Errorf("PDB count = %d, want 2", len(list.Items))
		}
	})

	t.Run("skips PDBs when ReplicaCount<2", func(t *testing.T) {
		cluster := newCluster("pdb2", "default")
		cluster.Spec.ShardCount = 2
		cluster.Spec.ReplicaCount = 1

		r := newTestReconcilerFull(cluster)
		if err := r.reconcilePodDisruptionBudgets(ctx, cluster); err != nil {
			t.Fatalf("reconcilePDBs: %v", err)
		}
		var list policyv1.PodDisruptionBudgetList
		_ = r.List(ctx, &list, client.InNamespace("default"))
		if len(list.Items) != 0 {
			t.Errorf("should not create PDB when ReplicaCount<2, got %d", len(list.Items))
		}
	})

	t.Run("respects user MinAvailable", func(t *testing.T) {
		cluster := newCluster("pdb3", "default")
		cluster.Spec.ShardCount = 1
		cluster.Spec.ReplicaCount = 3
		v := intstr.FromInt(2)
		cluster.Spec.PodDisruptionBudget = &v1alpha1.PodDisruptionBudgetSpec{MinAvailable: &v}

		r := newTestReconcilerFull(cluster)
		if err := r.reconcilePodDisruptionBudgets(ctx, cluster); err != nil {
			t.Fatalf("reconcilePDBs: %v", err)
		}
		var pdb policyv1.PodDisruptionBudget
		_ = r.Get(ctx, types.NamespacedName{
			Name:      translator.ShardPDBName(cluster, 0),
			Namespace: "default",
		}, &pdb)
		if pdb.Spec.MinAvailable == nil || pdb.Spec.MinAvailable.IntValue() != 2 {
			t.Errorf("MinAvailable = %v, want 2", pdb.Spec.MinAvailable)
		}
	})
}

// ============================================================================
// initCluster with fake redis client
// ============================================================================

func TestInitClusterWithFakeRedis(t *testing.T) {
	ctx := context.Background()
	cluster := newCluster("init1", "default")
	cluster.Spec.ShardCount = 3
	cluster.Spec.ReplicaCount = 2
	cluster.Spec.Port = 6379

	addrs := []podAddr{
		{Name: "init1-shard-0-0", Addr: "10.0.0.1:6379", Shard: 0, Ordinal: 0},
		{Name: "init1-shard-0-1", Addr: "10.0.0.2:6379", Shard: 0, Ordinal: 1},
		{Name: "init1-shard-1-0", Addr: "10.0.0.3:6379", Shard: 1, Ordinal: 0},
		{Name: "init1-shard-1-1", Addr: "10.0.0.4:6379", Shard: 1, Ordinal: 1},
		{Name: "init1-shard-2-0", Addr: "10.0.0.5:6379", Shard: 2, Ordinal: 0},
		{Name: "init1-shard-2-1", Addr: "10.0.0.6:6379", Shard: 2, Ordinal: 1},
	}

	state := redisclient.NewFakeState()
	state.NodeID["10.0.0.1:6379"] = "nid-shard-0"
	state.NodeID["10.0.0.3:6379"] = "nid-shard-1"
	state.NodeID["10.0.0.5:6379"] = "nid-shard-2"

	r := newTestReconcilerFull(cluster)
	r.RedisClientFactory = redisclient.NewFakeFactory(state)

	if err := r.initCluster(ctx, cluster, addrs); err != nil {
		t.Fatalf("initCluster: %v", err)
	}

	// 断言 1：除 master[0] 外所有 pod 都被 MEET 过一次
	meets := 0
	for _, c := range state.Calls {
		if c.Cmd == "MEET" {
			meets++
		}
	}
	if meets != len(addrs)-1 {
		t.Errorf("MEET count = %d, want %d", meets, len(addrs)-1)
	}

	// 断言 2：三个 master 各收到 ADDSLOTS；总 slot 覆盖 0..16383
	slotCount := 0
	for _, c := range state.Calls {
		if c.Cmd == "ADDSLOTS" {
			slotCount += len(c.Args)
		}
	}
	if slotCount != 16384 {
		t.Errorf("total slot count = %d, want 16384", slotCount)
	}

	// 断言 3：每个 replica 都对对应 shard 的 master ID 做了 REPLICATE
	wantReplicate := map[string]string{
		"10.0.0.2:6379": "nid-shard-0",
		"10.0.0.4:6379": "nid-shard-1",
		"10.0.0.6:6379": "nid-shard-2",
	}
	got := map[string]string{}
	for _, c := range state.Calls {
		if c.Cmd == "REPLICATE" && len(c.Args) == 1 {
			got[c.Addr] = c.Args[0]
		}
	}
	for addr, wantID := range wantReplicate {
		if got[addr] != wantID {
			t.Errorf("replica %s REPLICATE = %q, want %q", addr, got[addr], wantID)
		}
	}
}

func TestInitClusterMeetFailurePropagated(t *testing.T) {
	ctx := context.Background()
	cluster := newCluster("init2", "default")
	cluster.Spec.ShardCount = 2
	cluster.Spec.ReplicaCount = 1
	cluster.Spec.Port = 6379

	addrs := []podAddr{
		{Name: "m0", Addr: "10.0.0.1:6379", Shard: 0, Ordinal: 0},
		{Name: "m1", Addr: "10.0.0.2:6379", Shard: 1, Ordinal: 0},
	}

	state := redisclient.NewFakeState()
	state.FailMeet["10.0.0.1:6379"] = errors.New("boom") // base client 发起的 MEET 全部失败

	r := newTestReconcilerFull(cluster)
	r.RedisClientFactory = redisclient.NewFakeFactory(state)

	err := r.initCluster(ctx, cluster, addrs)
	if err == nil {
		t.Fatal("expected MEET error, got nil")
	}
}

func TestInitClusterReplicateFailurePropagated(t *testing.T) {
	ctx := context.Background()
	cluster := newCluster("init3", "default")
	cluster.Spec.ShardCount = 1
	cluster.Spec.ReplicaCount = 2
	cluster.Spec.Port = 6379

	addrs := []podAddr{
		{Name: "m0", Addr: "10.0.0.1:6379", Shard: 0, Ordinal: 0},
		{Name: "r0", Addr: "10.0.0.2:6379", Shard: 0, Ordinal: 1},
	}
	state := redisclient.NewFakeState()
	state.FailReplicate["10.0.0.2:6379"] = errors.New("replicate nope")

	r := newTestReconcilerFull(cluster)
	r.RedisClientFactory = redisclient.NewFakeFactory(state)

	if err := r.initCluster(ctx, cluster, addrs); err == nil {
		t.Fatal("expected REPLICATE error, got nil")
	}
}

// ============================================================================
// Status: Conditions & Scaling phase
// ============================================================================

func TestReconcileStatusScalingPhase(t *testing.T) {
	ctx := context.Background()
	cluster := newCluster("sc1", "default")
	cluster.Spec.ShardCount = 1
	cluster.Spec.ReplicaCount = 3 // desired
	// sts 仍是 1 副本 → scaling
	replicas := int32(1)
	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      translator.ShardStatefulSetName(cluster, 0),
			Namespace: "default",
		},
		Spec:   appsv1.StatefulSetSpec{Replicas: &replicas},
		Status: appsv1.StatefulSetStatus{ReadyReplicas: 1},
	}
	r := newTestReconcilerFull(cluster, sts)

	if err := r.reconcileStatus(ctx, cluster); err != nil {
		t.Fatalf("reconcileStatus: %v", err)
	}
	var got v1alpha1.TendisCluster
	_ = r.Get(ctx, types.NamespacedName{Name: "sc1", Namespace: "default"}, &got)
	if got.Status.Phase != v1alpha1.ClusterPhaseScaling {
		t.Errorf("phase = %q, want Scaling", got.Status.Phase)
	}
}

func TestReconcileStatusConditionsReady(t *testing.T) {
	ctx := context.Background()
	cluster := newCluster("sc2", "default")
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
		Spec:   appsv1.StatefulSetSpec{Replicas: &replicas},
		Status: appsv1.StatefulSetStatus{ReadyReplicas: 1},
	}
	r := newTestReconcilerFull(cluster, sts)
	if err := r.reconcileStatus(ctx, cluster); err != nil {
		t.Fatalf("reconcileStatus: %v", err)
	}

	var got v1alpha1.TendisCluster
	_ = r.Get(ctx, types.NamespacedName{Name: "sc2", Namespace: "default"}, &got)
	if got.Status.Phase != v1alpha1.ClusterPhaseRunning {
		t.Errorf("phase = %q", got.Status.Phase)
	}
	// Ready condition 应为 True
	foundReadyTrue := false
	for _, c := range got.Status.Conditions {
		if c.Type == v1alpha1.ConditionReady && c.Status == metav1.ConditionTrue {
			foundReadyTrue = true
		}
	}
	if !foundReadyTrue {
		t.Errorf("Ready condition should be True, got %+v", got.Status.Conditions)
	}
}

// ============================================================================
// Reconcile: finalizer add on first pass
// ============================================================================

func TestReconcileAddsFinalizerOnFirstPass(t *testing.T) {
	ctx := context.Background()
	cluster := newCluster("fin1", "default")
	cluster.Finalizers = nil

	r := newTestReconcilerFull(cluster)
	_, err := r.Reconcile(ctx, ctrlRequest("fin1", "default"))
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	var got v1alpha1.TendisCluster
	_ = r.Get(ctx, types.NamespacedName{Name: "fin1", Namespace: "default"}, &got)
	found := false
	for _, f := range got.Finalizers {
		if f == v1alpha1.TendisClusterFinalizer {
			found = true
		}
	}
	if !found {
		t.Error("finalizer not added on first pass")
	}
}

func ctrlRequest(name, ns string) ctrl.Request {
	return ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: ns}}
}
