package controller

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"github.com/redis/go-redis/v9"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	v1alpha1 "tendis-operator/apis/v1alpha1"
	"tendis-operator/pkg/translator"
)

type TendisClusterReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Log      logr.Logger
	Recorder record.EventRecorder
}

//+kubebuilder:rbac:groups=tendis.io,resources=tendisclusters,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=tendis.io,resources=tendisclusters/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=tendis.io,resources=tendisclusters/finalizers,verbs=update
//+kubebuilder:rbac:groups=apps,resources=statefulsets,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
//+kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch
//+kubebuilder:rbac:groups="",resources=events,verbs=create;patch

func (r *TendisClusterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := r.Log.WithValues("tendiscluster", req.NamespacedName)

	var cluster v1alpha1.TendisCluster
	if err := r.Get(ctx, req.NamespacedName, &cluster); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	specChanged := cluster.Generation != cluster.Status.ObservedGeneration

	// Phase 1: ConfigMap
	if err := r.reconcileConfigMap(ctx, &cluster); err != nil {
		log.Error(err, "failed to reconcile configmap")
		return ctrl.Result{}, err
	}

	// Phase 2: Headless Service
	if err := r.reconcileService(ctx, &cluster, translator.BuildHeadlessService(&cluster)); err != nil {
		log.Error(err, "failed to reconcile headless service")
		return ctrl.Result{}, err
	}

	// Phase 3: Client Service
	if err := r.reconcileService(ctx, &cluster, translator.BuildClientService(&cluster)); err != nil {
		log.Error(err, "failed to reconcile client service")
		return ctrl.Result{}, err
	}

	// Phase 4: StatefulSets
	if err := r.reconcileStatefulSets(ctx, &cluster, specChanged); err != nil {
		log.Error(err, "failed to reconcile statefulsets")
		return ctrl.Result{}, err
	}

	// Phase 5: Cleanup excess shards
	if err := r.cleanupExcessShards(ctx, &cluster); err != nil {
		log.Error(err, "failed to cleanup excess shards")
		return ctrl.Result{}, err
	}

	// Phase 6: Cluster initialization
	result, err := r.reconcileCluster(ctx, &cluster)
	if err != nil {
		log.Error(err, "failed to reconcile cluster")
		return ctrl.Result{}, err
	}

	// Phase 7: Status
	if err := r.reconcileStatus(ctx, &cluster); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{Requeue: true}, nil
		}
		log.Error(err, "failed to update status")
	}

	return result, nil
}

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

	if !equality.Semantic.DeepEqual(current.Spec.Ports, desired.Spec.Ports) {
		current.Spec.Ports = desired.Spec.Ports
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
		!equality.Semantic.DeepEqual(current.Spec.Template.Spec.Containers, desired.Spec.Template.Spec.Containers) {
		current.Spec.Replicas = desired.Spec.Replicas
		current.Spec.Template = desired.Spec.Template
		return r.Update(ctx, &current)
	}
	return nil
}

func (r *TendisClusterReconciler) cleanupExcessShards(ctx context.Context, cluster *v1alpha1.TendisCluster) error {
	var stsList appsv1.StatefulSetList
	err := r.List(ctx, &stsList,
		client.InNamespace(cluster.Namespace),
		client.MatchingLabels{translator.LabelClusterName: cluster.Name},
	)
	if err != nil {
		return err
	}

	for i := range stsList.Items {
		sts := &stsList.Items[i]
		if !metav1.IsControlledBy(sts, cluster) {
			continue
		}
		idx := parseShardIndex(sts.Name, cluster.Name)
		if idx >= 0 && idx >= cluster.Spec.ShardCount {
			if err := r.Delete(ctx, sts); err != nil && !apierrors.IsNotFound(err) {
				return err
			}
			r.Recorder.Event(cluster, corev1.EventTypeNormal, "ExcessShardDeleted",
				fmt.Sprintf("Deleted excess shard %d", idx))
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
// Cluster initialization via go-redis
// ============================================================================

type podAddr struct {
	Name    string
	Addr    string // ip:port
	Shard   int32
	Ordinal int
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

	// 标记初始化完成
	now := metav1.Now()
	var current v1alpha1.TendisCluster
	if err := r.Get(ctx, types.NamespacedName{Namespace: cluster.Namespace, Name: cluster.Name}, &current); err != nil {
		return ctrl.Result{}, err
	}
	current.Status.ClusterInitializedTime = &now
	current.Status.ClusterOK = true
	current.Status.Phase = v1alpha1.ClusterPhaseRunning
	if err := r.Status().Update(ctx, &current); err != nil {
		return ctrl.Result{}, err
	}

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

func (r *TendisClusterReconciler) newRedisClient(addr, password string) *redis.Client {
	return redis.NewClient(&redis.Options{
		Addr:         addr,
		Password:     password,
		DialTimeout:  5 * time.Second,
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 5 * time.Second,
	})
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

	// Step 1: CLUSTER MEET
	baseClient := r.newRedisClient(masters[0].Addr, password)
	defer baseClient.Close()

	for _, a := range addrs {
		if a.Name == masters[0].Name {
			continue
		}
		host, portStr, _ := net.SplitHostPort(a.Addr)
		if err := baseClient.Do(ctx, "CLUSTER", "MEET", host, portStr).Err(); err != nil {
			return fmt.Errorf("CLUSTER MEET %s failed: %w", a.Name, err)
		}
	}

	time.Sleep(2 * time.Second)

	// Step 2: CLUSTER ADDSLOTS
	totalSlots := int32(16384)
	perShard := totalSlots / int32(len(masters))

	for i, m := range masters {
		start := int32(i) * perShard
		end := start + perShard - 1
		if i == len(masters)-1 {
			end = totalSlots - 1
		}

		mc := r.newRedisClient(m.Addr, password)
		batchSize := int32(1000)
		for s := start; s <= end; s += batchSize {
			batchEnd := s + batchSize - 1
			if batchEnd > end {
				batchEnd = end
			}
			args := []interface{}{"CLUSTER", "ADDSLOTS"}
			for slot := s; slot <= batchEnd; slot++ {
				args = append(args, slot)
			}
			if err := mc.Do(ctx, args...).Err(); err != nil {
				mc.Close()
				return fmt.Errorf("ADDSLOTS %s slots %d-%d: %w", m.Name, s, batchEnd, err)
			}
		}
		mc.Close()

		r.Log.Info("slots assigned", "master", m.Name, "range", fmt.Sprintf("%d-%d", start, end))
	}

	// Step 3: CLUSTER REPLICATE
	if len(replicas) > 0 {
		time.Sleep(2 * time.Second)

		masterIDs := make(map[int32]string)
		for _, m := range masters {
			mc := r.newRedisClient(m.Addr, password)
			id, err := mc.Do(ctx, "CLUSTER", "MYID").Text()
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
			rc := r.newRedisClient(rep.Addr, password)
			err := rc.Do(ctx, "CLUSTER", "REPLICATE", masterID).Err()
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

	phase := cluster.Status.Phase
	switch {
	case totalNodes == 0:
		phase = v1alpha1.ClusterPhasePending
	case readyNodes < totalNodes:
		phase = v1alpha1.ClusterPhaseCreating
	case cluster.Status.ClusterInitializedTime == nil:
		phase = v1alpha1.ClusterPhaseInitializing
	default:
		phase = v1alpha1.ClusterPhaseRunning
	}

	if cluster.Status.Phase == phase &&
		cluster.Status.Nodes == totalNodes &&
		cluster.Status.ReadyNodes == readyNodes &&
		cluster.Status.ObservedGeneration == cluster.Generation {
		return nil
	}

	var current v1alpha1.TendisCluster
	if err := r.Get(ctx, types.NamespacedName{Namespace: cluster.Namespace, Name: cluster.Name}, &current); err != nil {
		return err
	}
	current.Status.Phase = phase
	current.Status.Nodes = totalNodes
	current.Status.ReadyNodes = readyNodes
	current.Status.Shards = shards
	current.Status.ObservedGeneration = current.Generation

	return r.Status().Update(ctx, &current)
}

func (r *TendisClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("tendiscluster-reconciler").
		For(&v1alpha1.TendisCluster{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Owns(&appsv1.StatefulSet{}).
		Owns(&corev1.Service{}).
		Owns(&corev1.ConfigMap{}).
		Complete(r)
}
