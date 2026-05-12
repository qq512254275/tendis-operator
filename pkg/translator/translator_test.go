package translator

import (
	"strings"
	"testing"

	v1alpha1 "tendis-operator/apis/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func newTestCluster() *v1alpha1.TendisCluster {
	return &v1alpha1.TendisCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-cache",
			Namespace: "default",
		},
		Spec: v1alpha1.TendisClusterSpec{
			ShardCount:   3,
			ReplicaCount: 2,
			Image:        "tendisplus:2.8.3",
			Port:         6379,
		},
	}
}

func TestClusterLabels(t *testing.T) {
	cluster := newTestCluster()
	labels := ClusterLabels(cluster)

	if labels[LabelClusterName] != "test-cache" {
		t.Errorf("LabelClusterName = %q, want %q", labels[LabelClusterName], "test-cache")
	}
}

func TestShardLabels(t *testing.T) {
	cluster := newTestCluster()
	labels := ShardLabels(cluster, 2)

	if labels[LabelClusterName] != "test-cache" {
		t.Errorf("LabelClusterName = %q, want %q", labels[LabelClusterName], "test-cache")
	}
	if labels[LabelShardIndex] != "2" {
		t.Errorf("LabelShardIndex = %q, want %q", labels[LabelShardIndex], "2")
	}
}

func TestNameGenerators(t *testing.T) {
	cluster := newTestCluster()

	tests := []struct {
		name string
		got  string
		want string
	}{
		{"ShardStatefulSetName-0", ShardStatefulSetName(cluster, 0), "test-cache-shard-0"},
		{"ShardStatefulSetName-5", ShardStatefulSetName(cluster, 5), "test-cache-shard-5"},
		{"HeadlessServiceName", HeadlessServiceName(cluster), "test-cache-headless"},
		{"ClientServiceName", ClientServiceName(cluster), "test-cache"},
		{"ConfigMapName", ConfigMapName(cluster), "test-cache-config"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Errorf("got %q, want %q", tt.got, tt.want)
			}
		})
	}
}

func TestBuildConfigMap(t *testing.T) {
	t.Run("default port", func(t *testing.T) {
		cluster := newTestCluster()
		cluster.Spec.Port = 0 // should default to 6379
		cm := BuildConfigMap(cluster)

		conf := cm.Data["tendisplus.conf"]
		if conf == "" {
			t.Fatal("tendisplus.conf is empty")
		}
		if !strings.Contains(conf, "port 6379") {
			t.Error("missing 'port 6379'")
		}
	})

	t.Run("custom port", func(t *testing.T) {
		cluster := newTestCluster()
		cluster.Spec.Port = 51002
		cm := BuildConfigMap(cluster)

		conf := cm.Data["tendisplus.conf"]
		if !strings.Contains(conf, "port 51002") {
			t.Error("missing 'port 51002'")
		}
	})

	t.Run("cluster enabled", func(t *testing.T) {
		cluster := newTestCluster()
		cm := BuildConfigMap(cluster)

		conf := cm.Data["tendisplus.conf"]
		if !strings.Contains(conf, "cluster-enabled true") {
			t.Error("missing 'cluster-enabled true'")
		}
		if !strings.Contains(conf, "daemon off") {
			t.Error("missing 'daemon off'")
		}
	})

	t.Run("custom config", func(t *testing.T) {
		cluster := newTestCluster()
		cluster.Spec.CustomConfig = map[string]string{
			"rocks.blockcachemb": "2048",
			"executorThreadNum":  "16",
		}
		cm := BuildConfigMap(cluster)

		conf := cm.Data["tendisplus.conf"]
		if !strings.Contains(conf, "rocks.blockcachemb 2048") {
			t.Error("missing custom config rocks.blockcachemb")
		}
		if !strings.Contains(conf, "executorThreadNum 16") {
			t.Error("missing custom config executorThreadNum")
		}
	})

	t.Run("metadata", func(t *testing.T) {
		cluster := newTestCluster()
		cm := BuildConfigMap(cluster)

		if cm.Name != "test-cache-config" {
			t.Errorf("name = %q, want %q", cm.Name, "test-cache-config")
		}
		if cm.Namespace != "default" {
			t.Errorf("namespace = %q, want %q", cm.Namespace, "default")
		}
	})
}

func TestBuildShardStatefulSet(t *testing.T) {
	t.Run("basic properties", func(t *testing.T) {
		cluster := newTestCluster()
		sts := BuildShardStatefulSet(cluster, 1)

		if sts.Name != "test-cache-shard-1" {
			t.Errorf("name = %q, want %q", sts.Name, "test-cache-shard-1")
		}
		if *sts.Spec.Replicas != 2 {
			t.Errorf("replicas = %d, want 2", *sts.Spec.Replicas)
		}
		if sts.Spec.ServiceName != "test-cache-headless" {
			t.Errorf("serviceName = %q, want %q", sts.Spec.ServiceName, "test-cache-headless")
		}
	})

	t.Run("container", func(t *testing.T) {
		cluster := newTestCluster()
		sts := BuildShardStatefulSet(cluster, 0)

		containers := sts.Spec.Template.Spec.Containers
		if len(containers) != 1 {
			t.Fatalf("container count = %d, want 1", len(containers))
		}
		c := containers[0]
		if c.Image != "tendisplus:2.8.3" {
			t.Errorf("image = %q, want %q", c.Image, "tendisplus:2.8.3")
		}
		if len(c.Command) == 0 || c.Command[0] != "tendisplus" {
			t.Errorf("command = %v, want [tendisplus ...]", c.Command)
		}
		if len(c.Ports) != 2 {
			t.Fatalf("ports count = %d, want 2", len(c.Ports))
		}
		if c.Ports[0].ContainerPort != 6379 {
			t.Errorf("port[0] = %d, want 6379", c.Ports[0].ContainerPort)
		}
		if c.Ports[1].ContainerPort != 16379 {
			t.Errorf("port[1] = %d, want 16379", c.Ports[1].ContainerPort)
		}
	})

	t.Run("with storage", func(t *testing.T) {
		cluster := newTestCluster()
		sc := "local-path"
		cluster.Spec.Storage = &v1alpha1.TendisStorage{
			StorageClassName: &sc,
			Size:             resource.MustParse("10Gi"),
		}
		sts := BuildShardStatefulSet(cluster, 0)

		if len(sts.Spec.VolumeClaimTemplates) != 1 {
			t.Fatalf("VCT count = %d, want 1", len(sts.Spec.VolumeClaimTemplates))
		}
		vct := sts.Spec.VolumeClaimTemplates[0]
		if vct.Name != "tendis-data" {
			t.Errorf("VCT name = %q, want %q", vct.Name, "tendis-data")
		}
		if *vct.Spec.StorageClassName != "local-path" {
			t.Errorf("storageClass = %q, want %q", *vct.Spec.StorageClassName, "local-path")
		}
	})

	t.Run("without storage uses emptyDir", func(t *testing.T) {
		cluster := newTestCluster()
		cluster.Spec.Storage = nil
		sts := BuildShardStatefulSet(cluster, 0)

		if len(sts.Spec.VolumeClaimTemplates) != 0 {
			t.Errorf("VCT count = %d, want 0", len(sts.Spec.VolumeClaimTemplates))
		}
		found := false
		for _, v := range sts.Spec.Template.Spec.Volumes {
			if v.Name == "tendis-data" && v.EmptyDir != nil {
				found = true
			}
		}
		if !found {
			t.Error("emptyDir volume 'tendis-data' not found")
		}
	})

	t.Run("password secret", func(t *testing.T) {
		cluster := newTestCluster()
		cluster.Spec.PasswordSecret = &v1alpha1.PasswordSecretRef{
			Name: "my-secret",
			Key:  "pw",
		}
		sts := BuildShardStatefulSet(cluster, 0)

		c := sts.Spec.Template.Spec.Containers[0]
		found := false
		for _, env := range c.Env {
			if env.Name == "TENDIS_PASSWORD" && env.ValueFrom != nil &&
				env.ValueFrom.SecretKeyRef.Name == "my-secret" &&
				env.ValueFrom.SecretKeyRef.Key == "pw" {
				found = true
			}
		}
		if !found {
			t.Error("TENDIS_PASSWORD env not found or incorrect")
		}
	})

	t.Run("image pull secret", func(t *testing.T) {
		cluster := newTestCluster()
		cluster.Spec.ImagePullSecret = "registry-cred"
		sts := BuildShardStatefulSet(cluster, 0)

		secrets := sts.Spec.Template.Spec.ImagePullSecrets
		if len(secrets) != 1 || secrets[0].Name != "registry-cred" {
			t.Errorf("imagePullSecrets = %v, want [{registry-cred}]", secrets)
		}
	})
}

func TestBuildHeadlessService(t *testing.T) {
	cluster := newTestCluster()
	svc := BuildHeadlessService(cluster)

	if svc.Name != "test-cache-headless" {
		t.Errorf("name = %q, want %q", svc.Name, "test-cache-headless")
	}
	if svc.Spec.ClusterIP != corev1.ClusterIPNone {
		t.Errorf("clusterIP = %q, want None", svc.Spec.ClusterIP)
	}
	if !svc.Spec.PublishNotReadyAddresses {
		t.Error("PublishNotReadyAddresses = false, want true")
	}
	if len(svc.Spec.Ports) != 2 {
		t.Fatalf("ports count = %d, want 2", len(svc.Spec.Ports))
	}
	if svc.Spec.Ports[0].Port != 6379 {
		t.Errorf("port[0] = %d, want 6379", svc.Spec.Ports[0].Port)
	}
	if svc.Spec.Ports[1].Port != 16379 {
		t.Errorf("port[1] = %d, want 16379", svc.Spec.Ports[1].Port)
	}
}

func TestBuildClientService(t *testing.T) {
	t.Run("default port", func(t *testing.T) {
		cluster := newTestCluster()
		svc := BuildClientService(cluster)

		if svc.Name != "test-cache" {
			t.Errorf("name = %q, want %q", svc.Name, "test-cache")
		}
		if svc.Spec.ClusterIP == corev1.ClusterIPNone {
			t.Error("client service should NOT be headless")
		}
		if len(svc.Spec.Ports) != 1 {
			t.Fatalf("ports count = %d, want 1", len(svc.Spec.Ports))
		}
		if svc.Spec.Ports[0].Port != 6379 {
			t.Errorf("port = %d, want 6379", svc.Spec.Ports[0].Port)
		}
	})

	t.Run("custom port", func(t *testing.T) {
		cluster := newTestCluster()
		cluster.Spec.Port = 51002
		svc := BuildClientService(cluster)

		if svc.Spec.Ports[0].Port != 51002 {
			t.Errorf("port = %d, want 51002", svc.Spec.Ports[0].Port)
		}
	})
}

func TestBuildHeadlessServiceCustomPort(t *testing.T) {
	cluster := newTestCluster()
	cluster.Spec.Port = 8000
	svc := BuildHeadlessService(cluster)

	if svc.Spec.Ports[0].Port != 8000 {
		t.Errorf("tendis port = %d, want 8000", svc.Spec.Ports[0].Port)
	}
	if svc.Spec.Ports[1].Port != 18000 {
		t.Errorf("bus port = %d, want 18000", svc.Spec.Ports[1].Port)
	}
}

func TestBuildShardStatefulSetDefaultPort(t *testing.T) {
	cluster := newTestCluster()
	cluster.Spec.Port = 0 // should default to 6379
	sts := BuildShardStatefulSet(cluster, 0)

	c := sts.Spec.Template.Spec.Containers[0]
	if c.Ports[0].ContainerPort != 6379 {
		t.Errorf("port = %d, want 6379", c.Ports[0].ContainerPort)
	}
	if c.Ports[1].ContainerPort != 16379 {
		t.Errorf("bus port = %d, want 16379", c.Ports[1].ContainerPort)
	}
}

func TestBuildShardStatefulSetCustomPort(t *testing.T) {
	cluster := newTestCluster()
	cluster.Spec.Port = 51002
	sts := BuildShardStatefulSet(cluster, 0)

	c := sts.Spec.Template.Spec.Containers[0]
	if c.Ports[0].ContainerPort != 51002 {
		t.Errorf("port = %d, want 51002", c.Ports[0].ContainerPort)
	}
	if c.Ports[1].ContainerPort != 61002 {
		t.Errorf("bus port = %d, want 61002", c.Ports[1].ContainerPort)
	}
}

func TestBuildShardStatefulSetPasswordDefaultKey(t *testing.T) {
	cluster := newTestCluster()
	cluster.Spec.PasswordSecret = &v1alpha1.PasswordSecretRef{
		Name: "my-secret",
		Key:  "", // should default to "password"
	}
	sts := BuildShardStatefulSet(cluster, 0)

	c := sts.Spec.Template.Spec.Containers[0]
	found := false
	for _, env := range c.Env {
		if env.Name == "TENDIS_PASSWORD" && env.ValueFrom != nil &&
			env.ValueFrom.SecretKeyRef.Key == "password" {
			found = true
		}
	}
	if !found {
		t.Error("TENDIS_PASSWORD with default key 'password' not found")
	}
}
