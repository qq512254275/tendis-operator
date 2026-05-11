package e2e

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "tendis-operator/apis/v1alpha1"
)

var (
	e2eClient    client.Client
	e2eCtx       context.Context
	e2eNamespace string
	tendisImage  string
)

func TestMain(m *testing.M) {
	e2eCtx = context.Background()

	tendisImage = os.Getenv("TENDIS_IMAGE")
	if tendisImage == "" {
		tendisImage = "tendisplus:2.8.3"
	}

	kubeconfig := os.Getenv("KUBECONFIG")
	if kubeconfig == "" {
		home, _ := os.UserHomeDir()
		kubeconfig = home + "/.kube/config"
	}

	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to load kubeconfig: %v\n", err)
		os.Exit(1)
	}

	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)

	e2eClient, err = client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to create client: %v\n", err)
		os.Exit(1)
	}

	// Create test namespace
	e2eNamespace = fmt.Sprintf("tendis-e2e-%d", time.Now().Unix())
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: e2eNamespace}}
	if err := e2eClient.Create(e2eCtx, ns); err != nil {
		fmt.Fprintf(os.Stderr, "failed to create namespace %s: %v\n", e2eNamespace, err)
		os.Exit(1)
	}

	code := m.Run()

	// Cleanup
	_ = e2eClient.Delete(e2eCtx, ns)
	os.Exit(code)
}

// createCluster creates a TendisCluster and waits for it to reach desired phase
func createCluster(t *testing.T, name string, shards, replicas int32) *v1alpha1.TendisCluster {
	t.Helper()
	cluster := &v1alpha1.TendisCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: e2eNamespace,
		},
		Spec: v1alpha1.TendisClusterSpec{
			ShardCount:   shards,
			ReplicaCount: replicas,
			Image:        tendisImage,
			Port:         6379,
		},
	}
	if err := e2eClient.Create(e2eCtx, cluster); err != nil {
		t.Fatalf("failed to create TendisCluster: %v", err)
	}
	t.Cleanup(func() {
		_ = e2eClient.Delete(e2eCtx, cluster)
	})
	return cluster
}

// waitForPhase waits until TendisCluster reaches one of the desired phases
func waitForPhase(t *testing.T, name string, timeout time.Duration, phases ...v1alpha1.TendisClusterPhase) {
	t.Helper()
	phaseSet := make(map[v1alpha1.TendisClusterPhase]bool)
	for _, p := range phases {
		phaseSet[p] = true
	}

	err := wait.PollUntilContextTimeout(e2eCtx, 2*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		var c v1alpha1.TendisCluster
		if err := e2eClient.Get(ctx, types.NamespacedName{Namespace: e2eNamespace, Name: name}, &c); err != nil {
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			return false, err
		}
		return phaseSet[c.Status.Phase], nil
	})
	if err != nil {
		t.Fatalf("cluster %s did not reach phase %v within %v: %v", name, phases, timeout, err)
	}
}

// getPodIPs returns pod IPs for pods matching the given label selector
func getPodIPs(t *testing.T, labelKey, labelValue string) []string {
	t.Helper()
	var podList corev1.PodList
	err := e2eClient.List(e2eCtx, &podList,
		client.InNamespace(e2eNamespace),
		client.MatchingLabels{labelKey: labelValue},
	)
	if err != nil {
		t.Fatalf("failed to list pods: %v", err)
	}

	var ips []string
	for _, pod := range podList.Items {
		if pod.Status.PodIP != "" {
			ips = append(ips, pod.Status.PodIP)
		}
	}
	return ips
}
