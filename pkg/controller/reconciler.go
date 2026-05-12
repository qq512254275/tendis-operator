package controller

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	v1alpha1 "tendis-operator/apis/v1alpha1"
	"tendis-operator/pkg/redisclient"
	"tendis-operator/pkg/translator"
)

// TendisClusterReconciler 协调 TendisCluster 资源。
type TendisClusterReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Log      logr.Logger
	Recorder record.EventRecorder

	// RedisClientFactory 允许单测注入 fake 客户端；nil 时用 go-redis 默认实现。
	RedisClientFactory redisclient.Factory
}

//+kubebuilder:rbac:groups=tendis.io,resources=tendisclusters,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=tendis.io,resources=tendisclusters/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=tendis.io,resources=tendisclusters/finalizers,verbs=update
//+kubebuilder:rbac:groups=apps,resources=statefulsets,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups="",resources=persistentvolumeclaims,verbs=get;list;watch;delete
//+kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
//+kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch
//+kubebuilder:rbac:groups="",resources=events,verbs=create;patch
//+kubebuilder:rbac:groups=policy,resources=poddisruptionbudgets,verbs=get;list;watch;create;update;patch;delete

func (r *TendisClusterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := r.Log.WithValues("tendiscluster", req.NamespacedName)

	var cluster v1alpha1.TendisCluster
	if err := r.Get(ctx, req.NamespacedName, &cluster); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// ---- 删除处理：走 finalizer 清理 ----
	if !cluster.DeletionTimestamp.IsZero() {
		return r.handleDeletion(ctx, &cluster)
	}

	// 正常路径上先补上 finalizer
	if !controllerutil.ContainsFinalizer(&cluster, v1alpha1.TendisClusterFinalizer) {
		controllerutil.AddFinalizer(&cluster, v1alpha1.TendisClusterFinalizer)
		if err := r.Update(ctx, &cluster); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	specChanged := cluster.Generation != cluster.Status.ObservedGeneration

	// Phase 1: ConfigMap
	if err := r.reconcileConfigMap(ctx, &cluster); err != nil {
		log.Error(err, "failed to reconcile configmap")
		return ctrl.Result{}, err
	}

	// Phase 2/3: Services
	if err := r.reconcileService(ctx, &cluster, translator.BuildHeadlessService(&cluster)); err != nil {
		log.Error(err, "failed to reconcile headless service")
		return ctrl.Result{}, err
	}
	if err := r.reconcileService(ctx, &cluster, translator.BuildClientService(&cluster)); err != nil {
		log.Error(err, "failed to reconcile client service")
		return ctrl.Result{}, err
	}

	// Phase 4: StatefulSets
	if err := r.reconcileStatefulSets(ctx, &cluster, specChanged); err != nil {
		log.Error(err, "failed to reconcile statefulsets")
		return ctrl.Result{}, err
	}

	// Phase 5: 清理超出期望分片数的 StatefulSet + 其 PVC
	if err := r.cleanupExcessShards(ctx, &cluster); err != nil {
		log.Error(err, "failed to cleanup excess shards")
		return ctrl.Result{}, err
	}

	// Phase 6: PodDisruptionBudget
	if err := r.reconcilePodDisruptionBudgets(ctx, &cluster); err != nil {
		log.Error(err, "failed to reconcile PDBs")
		return ctrl.Result{}, err
	}

	// Phase 7: 集群初始化
	result, err := r.reconcileCluster(ctx, &cluster)
	if err != nil {
		log.Error(err, "failed to reconcile cluster")
		return ctrl.Result{}, err
	}

	// Phase 8: Status
	if err := r.reconcileStatus(ctx, &cluster); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{Requeue: true}, nil
		}
		log.Error(err, "failed to update status")
	}

	return result, nil
}

// ============================================================================
// Finalizer & deletion
// ============================================================================

func (r *TendisClusterReconciler) handleDeletion(ctx context.Context, cluster *v1alpha1.TendisCluster) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(cluster, v1alpha1.TendisClusterFinalizer) {
		return ctrl.Result{}, nil
	}

	// 按 KeepAfterDelete 决定是否清理 PVC。StatefulSet / Service / ConfigMap / PDB
	// 已经通过 OwnerReference 级联；VolumeClaimTemplates 生成的 PVC 默认不会被 K8s GC。
	if cluster.Spec.Storage != nil && !cluster.Spec.Storage.KeepAfterDelete {
		if err := r.deleteAllShardPVCs(ctx, cluster); err != nil {
			return ctrl.Result{}, err
		}
		r.Recorder.Event(cluster, corev1.EventTypeNormal, "PVCsDeleted", "deleted shard PVCs")
	}

	controllerutil.RemoveFinalizer(cluster, v1alpha1.TendisClusterFinalizer)
	if err := r.Update(ctx, cluster); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

func (r *TendisClusterReconciler) deleteAllShardPVCs(ctx context.Context, cluster *v1alpha1.TendisCluster) error {
	var pvcs corev1.PersistentVolumeClaimList
	if err := r.List(ctx, &pvcs,
		client.InNamespace(cluster.Namespace),
		client.MatchingLabels{translator.LabelClusterName: cluster.Name},
	); err != nil {
		return err
	}
	for i := range pvcs.Items {
		pvc := &pvcs.Items[i]
		if err := r.Delete(ctx, pvc); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete pvc %s: %w", pvc.Name, err)
		}
	}
	return nil
}

// ============================================================================
// ConfigMap / Service / StatefulSet
// ============================================================================

func (r *TendisClusterReconciler) reconcileConfigMap(ctx context.Context, cluster *v1alpha1.TendisCluster) error {
	desired := translator.BuildConfigMap(cluster)
	if err := ctrl.SetControllerReference(cluster, desired, r.Scheme); err != nil {
		return err
	}

	var current corev1.ConfigMap
	err := r.Get(ctx, client.ObjectKeyFromObject(desired), &current)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return r.Create(ctx, desired)
		}
		return err
	}

	if !equality.Semantic.DeepEqual(current.Data, desired.Data) {
		current.Data = desired.Data
		return r.Update(ctx, &current)
	}
	return nil
}

func (r *TendisClusterReconciler) reconcileService(ctx context.Context, cluster *v1alpha1.TendisCluster, desired *corev1.Service) error {
	if err := ctrl.SetControllerReference(cluster, desired, r.Scheme); err != nil {
		return err
	}

	var current corev1.Service
	err := r.Get(ctx, client.ObjectKeyFromObject(desired), &current)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return r.Create(ctx, desired)
		}
		return err
	}

	needUpdate := false
	if !equality.Semantic.DeepEqual(current.Spec.Ports, desired.Spec.Ports) {
		current.Spec.Ports = desired.Spec.Ports
		needUpdate = true
	}
	if !equality.Semantic.DeepEqual(current.Spec.Selector, desired.Spec.Selector) {
		current.Spec.Selector = desired.Spec.Selector
		needUpdate = true
	}
	if current.Spec.Type != desired.Spec.Type && desired.Spec.Type != "" {
		current.Spec.Type = desired.Spec.Type
		needUpdate = true
	}
	if needUpdate {
		return r.Update(ctx, &current)
	}
	return nil
}

func (r *TendisClusterReconciler) reconcileStatefulSets(ctx context.Context, cluster *v1alpha1.TendisCluster, specChanged bool) error {
	for i := int32(0); i < cluster.Spec.ShardCount; i++ {
		if err := r.reconcileShardSts(ctx, cluster, i, specChanged); err != nil {
			return fmt.Errorf("shard %d: %w", i, err)
		}
	}
	return nil
}

func (r *TendisClusterReconciler) reconcileShardSts(ctx context.Context, cluster *v1alpha1.TendisCluster, idx int32, specChanged bool) error {
	desired := translator.BuildShardStatefulSet(cluster, idx)
	if err := ctrl.SetControllerReference(cluster, desired, r.Scheme); err != nil {
		return err
	}

	var current appsv1.StatefulSet
	err := r.Get(ctx, client.ObjectKeyFromObject(desired), &current)
	if err != nil {
		if apierrors.IsNotFound(err) {
			r.Recorder.Event(cluster, corev1.EventTypeNormal, "ShardCreated",
				fmt.Sprintf("Creating shard %d StatefulSet %s", idx, desired.Name))
			return r.Create(ctx, desired)
		}
		return err
	}

	if !specChanged {
		return nil
	}

	if !equality.Semantic.DeepEqual(current.Spec.Replicas, desired.Spec.Replicas) ||
		!equality.Semantic.DeepEqual(current.Spec.Template.Spec.Containers, desired.Spec.Template.Spec.Containers) ||
		!equality.Semantic.DeepEqual(current.Spec.Template.Spec.NodeSelector, desired.Spec.Template.Spec.NodeSelector) ||
		!equality.Semantic.DeepEqual(current.Spec.Template.Spec.Tolerations, desired.Spec.Template.Spec.Tolerations) ||
		!equality.Semantic.DeepEqual(current.Spec.Template.Spec.Affinity, desired.Spec.Template.Spec.Affinity) ||
		!equality.Semantic.DeepEqual(current.Spec.Template.Spec.TopologySpreadConstraints, desired.Spec.Template.Spec.TopologySpreadConstraints) ||
		!equality.Semantic.DeepEqual(current.Spec.Template.Spec.SecurityContext, desired.Spec.Template.Spec.SecurityContext) ||
		current.Spec.Template.Spec.ServiceAccountName != desired.Spec.Template.Spec.ServiceAccountName {
		current.Spec.Replicas = desired.Spec.Replicas
		current.Spec.Template = desired.Spec.Template
		return r.Update(ctx, &current)
	}
	return nil
}

// cleanupExcessShards 删除超出 ShardCount 的 StatefulSet 及其 PVC。
func (r *TendisClusterReconciler) cleanupExcessShards(ctx context.Context, cluster *v1alpha1.TendisCluster) error {
	var stsList appsv1.StatefulSetList
	if err := r.List(ctx, &stsList,
		client.InNamespace(cluster.Namespace),
		client.MatchingLabels{translator.LabelClusterName: cluster.Name},
	); err != nil {
		return err
	}

	for i := range stsList.Items {
		sts := &stsList.Items[i]
		if !metav1.IsControlledBy(sts, cluster) {
			continue
		}
		idx := parseShardIndex(sts.Name, cluster.Name)
		if idx < 0 || idx < cluster.Spec.ShardCount {
			continue
		}

		if err := r.Delete(ctx, sts); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		// 删除该分片对应的 PVC（StatefulSet 的 VCT 不会在 sts 删除时自动清理）。
		if err := r.deletePVCsForShard(ctx, cluster, idx); err != nil {
			return err
		}
		r.Recorder.Event(cluster, corev1.EventTypeNormal, "ExcessShardDeleted",
			fmt.Sprintf("Deleted excess shard %d", idx))
	}
	return nil
}

func (r *TendisClusterReconciler) deletePVCsForShard(ctx context.Context, cluster *v1alpha1.TendisCluster, shardIdx int32) error {
	var pvcs corev1.PersistentVolumeClaimList
	if err := r.List(ctx, &pvcs,
		client.InNamespace(cluster.Namespace),
		client.MatchingLabels{
			translator.LabelClusterName: cluster.Name,
			translator.LabelShardIndex:  fmt.Sprintf("%d", shardIdx),
		},
	); err != nil {
		return err
	}
	for i := range pvcs.Items {
		pvc := &pvcs.Items[i]
		if err := r.Delete(ctx, pvc); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete pvc %s: %w", pvc.Name, err)
		}
	}
	return nil
}

func parseShardIndex(stsName, clusterName string) int32 {
	prefix := clusterName + "-shard-"
	if !strings.HasPrefix(stsName, prefix) {
		return -1
	}
	var idx int32
	if _, err := fmt.Sscanf(stsName[len(prefix):], "%d", &idx); err != nil {
		return -1
	}
	return idx
}

// ============================================================================
// PodDisruptionBudget
// ============================================================================

func (r *TendisClusterReconciler) reconcilePodDisruptionBudgets(ctx context.Context, cluster *v1alpha1.TendisCluster) error {
	// 单副本时 PDB 没有意义，反而会阻塞排空；此时不创建并清理历史 PDB。
	if cluster.Spec.ReplicaCount < 2 {
		return r.deleteAllShardPDBs(ctx, cluster)
	}

	for i := int32(0); i < cluster.Spec.ShardCount; i++ {
		desired := translator.BuildShardPodDisruptionBudget(cluster, i)
		if err := ctrl.SetControllerReference(cluster, desired, r.Scheme); err != nil {
			return err
		}
		var current policyv1.PodDisruptionBudget
		err := r.Get(ctx, client.ObjectKeyFromObject(desired), &current)
		if err != nil {
			if apierrors.IsNotFound(err) {
				if err := r.Create(ctx, desired); err != nil {
					return err
				}
				continue
			}
			return err
		}
		if !equality.Semantic.DeepEqual(current.Spec, desired.Spec) {
			current.Spec = desired.Spec
			if err := r.Update(ctx, &current); err != nil {
				return err
			}
		}
	}

	// 清理多余分片的 PDB
	var pdbs policyv1.PodDisruptionBudgetList
	if err := r.List(ctx, &pdbs,
		client.InNamespace(cluster.Namespace),
		client.MatchingLabels{translator.LabelClusterName: cluster.Name},
	); err != nil {
		return err
	}
	for i := range pdbs.Items {
		p := &pdbs.Items[i]
		if !metav1.IsControlledBy(p, cluster) {
			continue
		}
		idx := parseShardIndex(p.Name, cluster.Name)
		if idx >= cluster.Spec.ShardCount {
			if err := r.Delete(ctx, p); err != nil && !apierrors.IsNotFound(err) {
				return err
			}
		}
	}
	return nil
}

func (r *TendisClusterReconciler) deleteAllShardPDBs(ctx context.Context, cluster *v1alpha1.TendisCluster) error {
	var pdbs policyv1.PodDisruptionBudgetList
	if err := r.List(ctx, &pdbs,
		client.InNamespace(cluster.Namespace),
		client.MatchingLabels{translator.LabelClusterName: cluster.Name},
	); err != nil {
		return err
	}
	for i := range pdbs.Items {
		p := &pdbs.Items[i]
		if !metav1.IsControlledBy(p, cluster) {
			continue
		}
		if err := r.Delete(ctx, p); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

// ============================================================================
// Cluster initialization
// ============================================================================

type podAddr struct {
	Name    string
	Addr    string // ip:port
	Shard   int32
	Ordinal int
}

func (r *TendisClusterReconciler) factory() redisclient.Factory {
	if r.RedisClientFactory != nil {
		return r.RedisClientFactory
	}
	return redisclient.DefaultFactory
}

func (r *TendisClusterReconciler) reconcileCluster(ctx context.Context, cluster *v1alpha1.TendisCluster) (ctrl.Result, error) {
	if cluster.Status.ClusterInitializedTime != nil {
		return ctrl.Result{}, nil
	}

	allReady, addrs, err := r.getAllPodAddrs(ctx, cluster)
	if err != nil {
		return ctrl.Result{}, err
	}

	expected := cluster.Spec.ShardCount * cluster.Spec.ReplicaCount
	if !allReady || int32(len(addrs)) < expected {
		r.Log.Info("waiting for pods", "ready", len(addrs), "expected", expected)
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}

	if err := r.initCluster(ctx, cluster, addrs); err != nil {
		r.Log.Error(err, "cluster init failed")
		r.Recorder.Event(cluster, corev1.EventTypeWarning, "ClusterInitFailed", err.Error())
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	}

	now := metav1.Now()
	cluster.Status.ClusterInitializedTime = &now
	cluster.Status.ClusterOK = true

	r.Recorder.Event(cluster, corev1.EventTypeNormal, "ClusterInitialized",
		fmt.Sprintf("Tendis Cluster initialized with %d shards", cluster.Spec.ShardCount))
	return ctrl.Result{}, nil
}

func (r *TendisClusterReconciler) getAllPodAddrs(ctx context.Context, cluster *v1alpha1.TendisCluster) (bool, []podAddr, error) {
	port := cluster.Spec.Port
	if port == 0 {
		port = 6379
	}

	var addrs []podAddr
	allReady := true

	for shard := int32(0); shard < cluster.Spec.ShardCount; shard++ {
		stsName := translator.ShardStatefulSetName(cluster, shard)
		for ord := int32(0); ord < cluster.Spec.ReplicaCount; ord++ {
			podName := fmt.Sprintf("%s-%d", stsName, ord)
			var pod corev1.Pod
			if err := r.Get(ctx, types.NamespacedName{Namespace: cluster.Namespace, Name: podName}, &pod); err != nil {
				if apierrors.IsNotFound(err) {
					allReady = false
					continue
				}
				return false, nil, err
			}
			if pod.Status.PodIP == "" || !isPodReady(&pod) {
				allReady = false
				continue
			}
			addrs = append(addrs, podAddr{
				Name:    podName,
				Addr:    net.JoinHostPort(pod.Status.PodIP, fmt.Sprintf("%d", port)),
				Shard:   shard,
				Ordinal: int(ord),
			})
		}
	}
	return allReady, addrs, nil
}

func isPodReady(pod *corev1.Pod) bool {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

func (r *TendisClusterReconciler) getPassword(ctx context.Context, cluster *v1alpha1.TendisCluster) (string, error) {
	if cluster.Spec.PasswordSecret == nil {
		return "", nil
	}
	var secret corev1.Secret
	if err := r.Get(ctx, types.NamespacedName{
		Namespace: cluster.Namespace,
		Name:      cluster.Spec.PasswordSecret.Name,
	}, &secret); err != nil {
		return "", err
	}
	key := cluster.Spec.PasswordSecret.Key
	if key == "" {
		key = "password"
	}
	pw, ok := secret.Data[key]
	if !ok {
		return "", fmt.Errorf("key %q not found in secret %s", key, cluster.Spec.PasswordSecret.Name)
	}
	return string(pw), nil
}

func (r *TendisClusterReconciler) initCluster(ctx context.Context, cluster *v1alpha1.TendisCluster, addrs []podAddr) error {
	if len(addrs) == 0 {
		return fmt.Errorf("no pod addresses")
	}

	password, err := r.getPassword(ctx, cluster)
	if err != nil {
		return err
	}

	sort.Slice(addrs, func(i, j int) bool {
		if addrs[i].Shard != addrs[j].Shard {
			return addrs[i].Shard < addrs[j].Shard
		}
		return addrs[i].Ordinal < addrs[j].Ordinal
	})

	var masters, replicas []podAddr
	for _, a := range addrs {
		if a.Ordinal == 0 {
			masters = append(masters, a)
		} else {
			replicas = append(replicas, a)
		}
	}

	factory := r.factory()

	// Step 1: CLUSTER MEET
	baseClient := factory(masters[0].Addr, password)
	defer baseClient.Close()

	for _, a := range addrs {
		if a.Name == masters[0].Name {
			continue
		}
		host, portStr, _ := net.SplitHostPort(a.Addr)
		if err := baseClient.ClusterMeet(ctx, host, portStr); err != nil {
			return fmt.Errorf("CLUSTER MEET %s failed: %w", a.Name, err)
		}
	}

	// Step 2: CLUSTER ADDSLOTS
	totalSlots := int32(16384)
	perShard := totalSlots / int32(len(masters))

	for i, m := range masters {
		start := int32(i) * perShard
		end := start + perShard - 1
		if i == len(masters)-1 {
			end = totalSlots - 1
		}

		mc := factory(m.Addr, password)
		batchSize := int32(1000)
		for s := start; s <= end; s += batchSize {
			batchEnd := s + batchSize - 1
			if batchEnd > end {
				batchEnd = end
			}
			slots := make([]int32, 0, batchEnd-s+1)
			for slot := s; slot <= batchEnd; slot++ {
				slots = append(slots, slot)
			}
			if err := mc.ClusterAddSlots(ctx, slots...); err != nil {
				mc.Close()
				return fmt.Errorf("ADDSLOTS %s slots %d-%d: %w", m.Name, s, batchEnd, err)
			}
		}
		mc.Close()
		r.Log.Info("slots assigned", "master", m.Name, "range", fmt.Sprintf("%d-%d", start, end))
	}

	// Step 3: CLUSTER REPLICATE
	if len(replicas) > 0 {
		masterIDs := make(map[int32]string)
		for _, m := range masters {
			mc := factory(m.Addr, password)
			id, err := mc.ClusterMyID(ctx)
			mc.Close()
			if err != nil {
				return fmt.Errorf("CLUSTER MYID %s: %w", m.Name, err)
			}
			masterIDs[m.Shard] = strings.TrimSpace(id)
		}

		for _, rep := range replicas {
			masterID, ok := masterIDs[rep.Shard]
			if !ok {
				return fmt.Errorf("no master ID for shard %d", rep.Shard)
			}
			rc := factory(rep.Addr, password)
			err := rc.ClusterReplicate(ctx, masterID)
			rc.Close()
			if err != nil {
				return fmt.Errorf("REPLICATE %s: %w", rep.Name, err)
			}
			r.Log.Info("replica attached", "replica", rep.Name, "master", masterID)
		}
	}

	r.Log.Info("cluster init done", "masters", len(masters), "replicas", len(replicas))
	return nil
}

// ============================================================================
// Status
// ============================================================================

func (r *TendisClusterReconciler) reconcileStatus(ctx context.Context, cluster *v1alpha1.TendisCluster) error {
	var totalNodes, readyNodes int32
	var shards []v1alpha1.ShardStatus
	scaling := false

	for idx := int32(0); idx < cluster.Spec.ShardCount; idx++ {
		stsName := translator.ShardStatefulSetName(cluster, idx)
		var sts appsv1.StatefulSet
		if err := r.Get(ctx, types.NamespacedName{Namespace: cluster.Namespace, Name: stsName}, &sts); err != nil {
			if !apierrors.IsNotFound(err) {
				return err
			}
			continue
		}
		if sts.Spec.Replicas != nil {
			totalNodes += *sts.Spec.Replicas
			if *sts.Spec.Replicas != cluster.Spec.ReplicaCount {
				scaling = true
			}
		}
		readyNodes += sts.Status.ReadyReplicas

		ss := v1alpha1.ShardStatus{Index: idx}
		for ord := int32(0); ord < cluster.Spec.ReplicaCount; ord++ {
			podName := fmt.Sprintf("%s-%d", stsName, ord)
			if ord == 0 {
				ss.Master = podName
			} else {
				ss.Replicas = append(ss.Replicas, podName)
			}
		}
		shards = append(shards, ss)
	}

	phase := computePhase(cluster, totalNodes, readyNodes, scaling)

	// 更新 status（总是走 Status().Patch 避免 spec 被覆盖，且基于最新快照做 Conditions 变更）。
	var latest v1alpha1.TendisCluster
	if err := r.Get(ctx, types.NamespacedName{Namespace: cluster.Namespace, Name: cluster.Name}, &latest); err != nil {
		return err
	}

	newStatus := latest.Status.DeepCopy()
	newStatus.Phase = phase
	newStatus.Nodes = totalNodes
	newStatus.ReadyNodes = readyNodes
	newStatus.Shards = shards
	newStatus.ObservedGeneration = latest.Generation
	newStatus.ClusterOK = cluster.Status.ClusterOK
	newStatus.ClusterInitializedTime = cluster.Status.ClusterInitializedTime

	setClusterConditions(newStatus, phase, totalNodes, readyNodes, scaling)

	if equality.Semantic.DeepEqual(latest.Status, *newStatus) {
		return nil
	}
	latest.Status = *newStatus
	return r.Status().Update(ctx, &latest)
}

func computePhase(cluster *v1alpha1.TendisCluster, totalNodes, readyNodes int32, scaling bool) v1alpha1.TendisClusterPhase {
	switch {
	case totalNodes == 0:
		return v1alpha1.ClusterPhasePending
	case scaling:
		return v1alpha1.ClusterPhaseScaling
	case readyNodes < totalNodes:
		return v1alpha1.ClusterPhaseCreating
	case cluster.Status.ClusterInitializedTime == nil:
		return v1alpha1.ClusterPhaseInitializing
	default:
		return v1alpha1.ClusterPhaseRunning
	}
}

func setClusterConditions(status *v1alpha1.TendisClusterStatus, phase v1alpha1.TendisClusterPhase, totalNodes, readyNodes int32, scaling bool) {
	ready := metav1.Condition{
		Type:    v1alpha1.ConditionReady,
		Status:  metav1.ConditionFalse,
		Reason:  string(phase),
		Message: fmt.Sprintf("ready %d/%d", readyNodes, totalNodes),
	}
	if phase == v1alpha1.ClusterPhaseRunning && readyNodes == totalNodes && totalNodes > 0 {
		ready.Status = metav1.ConditionTrue
	}
	meta.SetStatusCondition(&status.Conditions, ready)

	progressing := metav1.Condition{
		Type:   v1alpha1.ConditionProgressing,
		Status: metav1.ConditionFalse,
		Reason: string(phase),
	}
	switch phase {
	case v1alpha1.ClusterPhaseRunning, v1alpha1.ClusterPhaseFailed:
		// steady / terminal states
	default:
		progressing.Status = metav1.ConditionTrue
		progressing.Message = fmt.Sprintf("phase=%s scaling=%t", phase, scaling)
	}
	meta.SetStatusCondition(&status.Conditions, progressing)

	degraded := metav1.Condition{
		Type:   v1alpha1.ConditionDegraded,
		Status: metav1.ConditionFalse,
		Reason: string(phase),
	}
	if phase == v1alpha1.ClusterPhaseFailed {
		degraded.Status = metav1.ConditionTrue
		degraded.Message = "cluster in failed state"
	}
	meta.SetStatusCondition(&status.Conditions, degraded)
}

func (r *TendisClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	concurrent := 1
	return ctrl.NewControllerManagedBy(mgr).
		Named("tendiscluster-reconciler").
		For(&v1alpha1.TendisCluster{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Owns(&appsv1.StatefulSet{}).
		Owns(&corev1.Service{}).
		Owns(&corev1.ConfigMap{}).
		Owns(&policyv1.PodDisruptionBudget{}).
		WithOptions(controller.Options{MaxConcurrentReconciles: concurrent}).
		Complete(r)
}

// SetupWithManagerConfigurable 允许在 main 里读取 CR-level 的 MaxConcurrentReconciles，
// 但启动阶段 manager 只能用一个值；多数场景直接调用 SetupWithManager 即可。
func (r *TendisClusterReconciler) SetupWithManagerConfigurable(mgr ctrl.Manager, maxConcurrent int) error {
	if maxConcurrent <= 0 {
		maxConcurrent = 1
	}
	return ctrl.NewControllerManagedBy(mgr).
		Named("tendiscluster-reconciler").
		For(&v1alpha1.TendisCluster{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Owns(&appsv1.StatefulSet{}).
		Owns(&corev1.Service{}).
		Owns(&corev1.ConfigMap{}).
		Owns(&policyv1.PodDisruptionBudget{}).
		WithOptions(controller.Options{MaxConcurrentReconciles: maxConcurrent}).
		Complete(r)
}
