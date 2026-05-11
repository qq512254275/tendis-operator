package integration

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "tendis-operator/apis/v1alpha1"
	"tendis-operator/pkg/translator"
)

func createNamespace(t *testing.T, prefix string) string {
	t.Helper()
	ns := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: prefix + "-",
		},
	}
	if err := k8sClient.Create(ctx, ns); err != nil {
		t.Fatalf("failed to create namespace: %v", err)
	}
	t.Cleanup(func() {
		_ = k8sClient.Delete(ctx, ns)
	})
	return ns.Name
}

func newCluster(ns, name string, shards, replicas int32) *v1alpha1.TendisCluster {
	return &v1alpha1.TendisCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ns,
		},
		Spec: v1alpha1.TendisClusterSpec{
			ShardCount:   shards,
			ReplicaCount: replicas,
			Image:        "tendisplus:test",
			Port:         6379,
		},
	}
}

func waitForResource(t *testing.T, key types.NamespacedName, obj client.Object, timeout time.Duration) {
	t.Helper()
	err := wait.PollUntilContextTimeout(ctx, 200*time.Millisecond, timeout, true, func(ctx2 context.Context) (bool, error) {
		if err := k8sClient.Get(ctx2, key, obj); err != nil {
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			return false, err
		}
		return true, nil
	})
	if err != nil {
		t.Fatalf("timed out waiting for %s/%s: %v", key.Namespace, key.Name, err)
	}
}

func waitForResourceDeleted(t *testing.T, key types.NamespacedName, obj client.Object, timeout time.Duration) {
	t.Helper()
	err := wait.PollUntilContextTimeout(ctx, 200*time.Millisecond, timeout, true, func(ctx2 context.Context) (bool, error) {
		if err := k8sClient.Get(ctx2, key, obj); err != nil {
			if apierrors.IsNotFound(err) {
				return true, nil
			}
			return false, err
		}
		return false, nil
	})
	if err != nil {
		t.Fatalf("timed out waiting for deletion of %s/%s: %v", key.Namespace, key.Name, err)
	}
}

// sigs.k8s.io/controller-runtime/pkg/client is re-exported via suite_test.go's k8sClient
// but we need the import for client.Object in waitForResource
// This is handled by the import of "sigs.k8s.io/controller-runtime/pkg/client" in suite_test.go
// and the package-level var k8sClient.

func TestCreateTendisCluster(t *testing.T) {
	ns := createNamespace(t, "create")
	cluster := newCluster(ns, "basic", 3, 2)

	if err := k8sClient.Create(ctx, cluster); err != nil {
		t.Fatalf("failed to create TendisCluster: %v", err)
	}

	timeout := 10 * time.Second

	// Verify StatefulSets created (one per shard)
	for i := int32(0); i < 3; i++ {
		stsName := translator.ShardStatefulSetName(cluster, i)
		var sts appsv1.StatefulSet
		waitForResource(t, types.NamespacedName{Namespace: ns, Name: stsName}, &sts, timeout)
		t.Logf("StatefulSet %s created", stsName)
	}

	// Verify Headless Service
	var headlessSvc corev1.Service
	waitForResource(t, types.NamespacedName{Namespace: ns, Name: translator.HeadlessServiceName(cluster)}, &headlessSvc, timeout)

	// Verify Client Service
	var clientSvc corev1.Service
	waitForResource(t, types.NamespacedName{Namespace: ns, Name: translator.ClientServiceName(cluster)}, &clientSvc, timeout)

	// Verify ConfigMap
	var cm corev1.ConfigMap
	waitForResource(t, types.NamespacedName{Namespace: ns, Name: translator.ConfigMapName(cluster)}, &cm, timeout)
}

func TestConfigMapContent(t *testing.T) {
	ns := createNamespace(t, "configmap")
	cluster := newCluster(ns, "cm-test", 3, 1)
	cluster.Spec.Port = 51002
	cluster.Spec.CustomConfig = map[string]string{
		"rocks.blockcachemb": "512",
	}

	if err := k8sClient.Create(ctx, cluster); err != nil {
		t.Fatalf("failed to create TendisCluster: %v", err)
	}

	var cm corev1.ConfigMap
	waitForResource(t, types.NamespacedName{Namespace: ns, Name: translator.ConfigMapName(cluster)}, &cm, 10*time.Second)

	conf, ok := cm.Data["tendisplus.conf"]
	if !ok {
		t.Fatal("tendisplus.conf not found in ConfigMap")
	}

	checks := []string{
		"port 51002",
		"cluster-enabled true",
		"daemon off",
		"rocks.blockcachemb 512",
	}
	for _, check := range checks {
		if !strings.Contains(conf, check) {
			t.Errorf("config missing %q", check)
		}
	}
}

func TestStatefulSetProperties(t *testing.T) {
	ns := createNamespace(t, "sts-props")
	cluster := newCluster(ns, "props-test", 3, 2)

	if err := k8sClient.Create(ctx, cluster); err != nil {
		t.Fatalf("failed to create TendisCluster: %v", err)
	}

	var sts appsv1.StatefulSet
	stsName := translator.ShardStatefulSetName(cluster, 0)
	waitForResource(t, types.NamespacedName{Namespace: ns, Name: stsName}, &sts, 10*time.Second)

	// Replicas
	if sts.Spec.Replicas == nil || *sts.Spec.Replicas != 2 {
		t.Errorf("replicas = %v, want 2", sts.Spec.Replicas)
	}

	// ServiceName
	if sts.Spec.ServiceName != translator.HeadlessServiceName(cluster) {
		t.Errorf("serviceName = %q, want %q", sts.Spec.ServiceName, translator.HeadlessServiceName(cluster))
	}

	// Image
	if len(sts.Spec.Template.Spec.Containers) == 0 {
		t.Fatal("no containers")
	}
	if sts.Spec.Template.Spec.Containers[0].Image != "tendisplus:test" {
		t.Errorf("image = %q, want %q", sts.Spec.Template.Spec.Containers[0].Image, "tendisplus:test")
	}
}

func TestOwnerReferences(t *testing.T) {
	ns := createNamespace(t, "owner")
	cluster := newCluster(ns, "owner-test", 3, 1)

	if err := k8sClient.Create(ctx, cluster); err != nil {
		t.Fatalf("failed to create TendisCluster: %v", err)
	}

	// Re-fetch to get UID
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "owner-test"}, cluster); err != nil {
		t.Fatalf("failed to get cluster: %v", err)
	}

	timeout := 10 * time.Second

	// Check StatefulSet owner
	var sts appsv1.StatefulSet
	waitForResource(t, types.NamespacedName{Namespace: ns, Name: translator.ShardStatefulSetName(cluster, 0)}, &sts, timeout)
	assertOwnerRef(t, sts.OwnerReferences, cluster.UID)

	// Check Headless Service owner
	var svc corev1.Service
	waitForResource(t, types.NamespacedName{Namespace: ns, Name: translator.HeadlessServiceName(cluster)}, &svc, timeout)
	assertOwnerRef(t, svc.OwnerReferences, cluster.UID)

	// Check ConfigMap owner
	var cm corev1.ConfigMap
	waitForResource(t, types.NamespacedName{Namespace: ns, Name: translator.ConfigMapName(cluster)}, &cm, timeout)
	assertOwnerRef(t, cm.OwnerReferences, cluster.UID)
}

func assertOwnerRef(t *testing.T, refs []metav1.OwnerReference, ownerUID types.UID) {
	t.Helper()
	for _, ref := range refs {
		if ref.UID == ownerUID {
			return
		}
	}
	t.Errorf("OwnerReference with UID %s not found in %v", ownerUID, refs)
}

func TestStatusUpdate(t *testing.T) {
	ns := createNamespace(t, "status")
	cluster := newCluster(ns, "status-test", 3, 1)

	if err := k8sClient.Create(ctx, cluster); err != nil {
		t.Fatalf("failed to create TendisCluster: %v", err)
	}

	// Wait for status to be updated
	err := wait.PollUntilContextTimeout(ctx, 500*time.Millisecond, 15*time.Second, true, func(ctx2 context.Context) (bool, error) {
		var c v1alpha1.TendisCluster
		if err := k8sClient.Get(ctx2, types.NamespacedName{Namespace: ns, Name: "status-test"}, &c); err != nil {
			return false, err
		}
		// Status should be non-empty after reconcile
		return c.Status.Phase != "", nil
	})
	if err != nil {
		t.Fatalf("timed out waiting for status update: %v", err)
	}

	var c v1alpha1.TendisCluster
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "status-test"}, &c); err != nil {
		t.Fatalf("failed to get cluster: %v", err)
	}

	// In envtest, pods won't actually start, so phase should be Pending or Creating
	validPhases := map[v1alpha1.TendisClusterPhase]bool{
		v1alpha1.ClusterPhasePending:      true,
		v1alpha1.ClusterPhaseCreating:     true,
		v1alpha1.ClusterPhaseInitializing: true,
	}
	if !validPhases[c.Status.Phase] {
		t.Errorf("phase = %q, want one of Pending/Creating/Initializing", c.Status.Phase)
	}
	t.Logf("status: phase=%s nodes=%d ready=%d", c.Status.Phase, c.Status.Nodes, c.Status.ReadyNodes)
}

func TestShardScaleDown(t *testing.T) {
	ns := createNamespace(t, "scaledown")
	cluster := newCluster(ns, "scale-test", 4, 1)

	if err := k8sClient.Create(ctx, cluster); err != nil {
		t.Fatalf("failed to create TendisCluster: %v", err)
	}

	timeout := 10 * time.Second

	// Wait for 4 StatefulSets
	for i := int32(0); i < 4; i++ {
		var sts appsv1.StatefulSet
		waitForResource(t, types.NamespacedName{Namespace: ns, Name: translator.ShardStatefulSetName(cluster, i)}, &sts, timeout)
	}

	// Scale down to 3
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "scale-test"}, cluster); err != nil {
		t.Fatalf("failed to get cluster: %v", err)
	}
	cluster.Spec.ShardCount = 3
	if err := k8sClient.Update(ctx, cluster); err != nil {
		t.Fatalf("failed to update cluster: %v", err)
	}

	// Wait for shard-3 to be deleted
	excessName := fmt.Sprintf("scale-test-shard-%d", 3)
	var sts appsv1.StatefulSet
	waitForResourceDeleted(t, types.NamespacedName{Namespace: ns, Name: excessName}, &sts, 15*time.Second)
	t.Log("excess shard deleted successfully")
}
