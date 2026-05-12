package translator

import (
	"strings"
	"testing"

	v1alpha1 "tendis-operator/apis/v1alpha1"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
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

func TestBuildShardStatefulSetProbes(t *testing.T) {
	cluster := newTestCluster()
	sts := BuildShardStatefulSet(cluster, 0)
	c := sts.Spec.Template.Spec.Containers[0]

	if c.ReadinessProbe == nil {
		t.Fatal("ReadinessProbe is nil")
	}
	if c.ReadinessProbe.TCPSocket == nil {
		t.Fatal("ReadinessProbe.TCPSocket is nil")
	}
	if c.ReadinessProbe.TCPSocket.Port.IntValue() != 6379 {
		t.Errorf("readiness probe port = %d, want 6379", c.ReadinessProbe.TCPSocket.Port.IntValue())
	}
	if c.ReadinessProbe.InitialDelaySeconds != 5 {
		t.Errorf("readiness InitialDelaySeconds = %d, want 5", c.ReadinessProbe.InitialDelaySeconds)
	}

	if c.LivenessProbe == nil {
		t.Fatal("LivenessProbe is nil")
	}
	if c.LivenessProbe.TCPSocket == nil {
		t.Fatal("LivenessProbe.TCPSocket is nil")
	}
	if c.LivenessProbe.TCPSocket.Port.IntValue() != 6379 {
		t.Errorf("liveness probe port = %d, want 6379", c.LivenessProbe.TCPSocket.Port.IntValue())
	}
	if c.LivenessProbe.InitialDelaySeconds != 15 {
		t.Errorf("liveness InitialDelaySeconds = %d, want 15", c.LivenessProbe.InitialDelaySeconds)
	}
}

func TestBuildShardStatefulSetResources(t *testing.T) {
	cluster := newTestCluster()
	cluster.Spec.Resources = corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("1"),
			corev1.ResourceMemory: resource.MustParse("2Gi"),
		},
		Limits: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("2"),
			corev1.ResourceMemory: resource.MustParse("4Gi"),
		},
	}
	sts := BuildShardStatefulSet(cluster, 0)
	c := sts.Spec.Template.Spec.Containers[0]

	if c.Resources.Requests.Cpu().Cmp(resource.MustParse("1")) != 0 {
		t.Errorf("cpu request = %s, want 1", c.Resources.Requests.Cpu())
	}
	if c.Resources.Limits.Memory().Cmp(resource.MustParse("4Gi")) != 0 {
		t.Errorf("memory limit = %s, want 4Gi", c.Resources.Limits.Memory())
	}
}

func TestBuildShardStatefulSetPodManagementPolicy(t *testing.T) {
	cluster := newTestCluster()
	sts := BuildShardStatefulSet(cluster, 0)

	if sts.Spec.PodManagementPolicy != appsv1.ParallelPodManagement {
		t.Errorf("PodManagementPolicy = %q, want %q", sts.Spec.PodManagementPolicy, appsv1.ParallelPodManagement)
	}
}

func TestBuildShardStatefulSetRevisionHistoryLimit(t *testing.T) {
	cluster := newTestCluster()
	sts := BuildShardStatefulSet(cluster, 0)

	if sts.Spec.RevisionHistoryLimit == nil || *sts.Spec.RevisionHistoryLimit != 1 {
		t.Errorf("RevisionHistoryLimit = %v, want 1", sts.Spec.RevisionHistoryLimit)
	}
}

func TestBuildShardStatefulSetVolumeMounts(t *testing.T) {
	cluster := newTestCluster()
	sts := BuildShardStatefulSet(cluster, 0)
	c := sts.Spec.Template.Spec.Containers[0]

	mountMap := make(map[string]string)
	for _, m := range c.VolumeMounts {
		mountMap[m.Name] = m.MountPath
	}

	if mountMap["tendis-data"] != "/data" {
		t.Errorf("tendis-data mount = %q, want /data", mountMap["tendis-data"])
	}
	if mountMap["tendis-conf"] != "/conf" {
		t.Errorf("tendis-conf mount = %q, want /conf", mountMap["tendis-conf"])
	}
}

func TestBuildShardStatefulSetConfigMapVolume(t *testing.T) {
	cluster := newTestCluster()
	sts := BuildShardStatefulSet(cluster, 0)

	found := false
	for _, v := range sts.Spec.Template.Spec.Volumes {
		if v.Name == "tendis-conf" && v.ConfigMap != nil {
			if v.ConfigMap.Name == ConfigMapName(cluster) {
				found = true
			}
		}
	}
	if !found {
		t.Error("tendis-conf volume not referencing the correct ConfigMap")
	}
}

func TestBuildShardStatefulSetStorageNilClassName(t *testing.T) {
	cluster := newTestCluster()
	cluster.Spec.Storage = &v1alpha1.TendisStorage{
		StorageClassName: nil, // use default StorageClass
		Size:             resource.MustParse("5Gi"),
	}
	sts := BuildShardStatefulSet(cluster, 0)

	if len(sts.Spec.VolumeClaimTemplates) != 1 {
		t.Fatalf("VCT count = %d, want 1", len(sts.Spec.VolumeClaimTemplates))
	}
	vct := sts.Spec.VolumeClaimTemplates[0]
	if vct.Spec.StorageClassName != nil {
		t.Errorf("StorageClassName = %v, want nil (default)", vct.Spec.StorageClassName)
	}
}

func TestBuildShardStatefulSetSelector(t *testing.T) {
	cluster := newTestCluster()
	sts := BuildShardStatefulSet(cluster, 2)

	sel := sts.Spec.Selector
	if sel == nil {
		t.Fatal("selector is nil")
	}
	if sel.MatchLabels[LabelClusterName] != "test-cache" {
		t.Errorf("selector cluster label = %q, want %q", sel.MatchLabels[LabelClusterName], "test-cache")
	}
	if sel.MatchLabels[LabelShardIndex] != "2" {
		t.Errorf("selector shard label = %q, want %q", sel.MatchLabels[LabelShardIndex], "2")
	}
}

func TestBuildHeadlessServiceSelector(t *testing.T) {
	cluster := newTestCluster()
	svc := BuildHeadlessService(cluster)

	if svc.Spec.Selector[LabelClusterName] != "test-cache" {
		t.Errorf("selector = %v, want cluster=test-cache", svc.Spec.Selector)
	}
}

func TestBuildClientServiceSelector(t *testing.T) {
	cluster := newTestCluster()
	svc := BuildClientService(cluster)

	if svc.Spec.Selector[LabelClusterName] != "test-cache" {
		t.Errorf("selector = %v, want cluster=test-cache", svc.Spec.Selector)
	}
	if svc.Spec.Type != corev1.ServiceTypeClusterIP {
		t.Errorf("type = %v, want ClusterIP", svc.Spec.Type)
	}
}

func TestBuildConfigMapAllFields(t *testing.T) {
	cluster := newTestCluster()
	cm := BuildConfigMap(cluster)
	conf := cm.Data["tendisplus.conf"]

	requiredLines := []string{
		"bind 0.0.0.0",
		"loglevel notice",
		"logdir /data/log",
		"dumpdir /data/dump",
		"dir /data/db",
		"slowlog /data/log/slowlog",
		"cluster-config-file /data/nodes.conf",
		"cluster-node-timeout 5000",
	}
	for _, line := range requiredLines {
		if !strings.Contains(conf, line) {
			t.Errorf("config missing %q", line)
		}
	}
}

func TestBuildConfigMapLabels(t *testing.T) {
	cluster := newTestCluster()
	cm := BuildConfigMap(cluster)

	if cm.Labels[LabelClusterName] != "test-cache" {
		t.Errorf("label %s = %q, want %q", LabelClusterName, cm.Labels[LabelClusterName], "test-cache")
	}
}

// ============================================================================
// Edge case tests
// ============================================================================

func TestBuildHeadlessServiceTargetPort(t *testing.T) {
	t.Run("default port", func(t *testing.T) {
		cluster := newTestCluster()
		svc := BuildHeadlessService(cluster)

		if svc.Spec.Ports[0].TargetPort.IntValue() != 6379 {
			t.Errorf("tendis TargetPort = %d, want 6379", svc.Spec.Ports[0].TargetPort.IntValue())
		}
		if svc.Spec.Ports[1].TargetPort.IntValue() != 16379 {
			t.Errorf("bus TargetPort = %d, want 16379", svc.Spec.Ports[1].TargetPort.IntValue())
		}
	})

	t.Run("custom port", func(t *testing.T) {
		cluster := newTestCluster()
		cluster.Spec.Port = 8000
		svc := BuildHeadlessService(cluster)

		if svc.Spec.Ports[0].TargetPort.IntValue() != 8000 {
			t.Errorf("tendis TargetPort = %d, want 8000", svc.Spec.Ports[0].TargetPort.IntValue())
		}
		if svc.Spec.Ports[1].TargetPort.IntValue() != 18000 {
			t.Errorf("bus TargetPort = %d, want 18000", svc.Spec.Ports[1].TargetPort.IntValue())
		}
	})
}

func TestBuildClientServiceTargetPort(t *testing.T) {
	cluster := newTestCluster()
	svc := BuildClientService(cluster)

	if svc.Spec.Ports[0].TargetPort.IntValue() != 6379 {
		t.Errorf("TargetPort = %d, want 6379", svc.Spec.Ports[0].TargetPort.IntValue())
	}
}

func TestBuildConfigMapCustomConfigOverrideBuiltin(t *testing.T) {
	cluster := newTestCluster()
	cluster.Spec.CustomConfig = map[string]string{
		"port": "9999",
	}
	cm := BuildConfigMap(cluster)
	conf := cm.Data["tendisplus.conf"]

	// Both the builtin "port 6379" and custom "port 9999" should appear
	if !strings.Contains(conf, "port 6379") {
		t.Error("missing builtin 'port 6379'")
	}
	if !strings.Contains(conf, "port 9999") {
		t.Error("missing custom 'port 9999'")
	}
}

func TestBuildShardStatefulSetLabelsNotPropagatedFromCluster(t *testing.T) {
	cluster := newTestCluster()
	cluster.Labels = map[string]string{
		"app":         "my-app",
		"environment": "staging",
	}
	sts := BuildShardStatefulSet(cluster, 0)

	// Only translator-generated labels should be present
	if _, ok := sts.Labels["app"]; ok {
		t.Error("cluster label 'app' should NOT propagate to StatefulSet")
	}
	if _, ok := sts.Labels["environment"]; ok {
		t.Error("cluster label 'environment' should NOT propagate to StatefulSet")
	}
	if sts.Labels[LabelClusterName] != "test-cache" {
		t.Errorf("missing expected label %s", LabelClusterName)
	}
}

func TestBuildConfigMapDefaultPortFallback(t *testing.T) {
	cluster := newTestCluster()
	cluster.Spec.Port = 0
	cm := BuildConfigMap(cluster)
	conf := cm.Data["tendisplus.conf"]

	if !strings.Contains(conf, "port 6379") {
		t.Error("config should contain 'port 6379' when Port=0")
	}
}

func TestBuildClientServiceDefaultPort(t *testing.T) {
	cluster := newTestCluster()
	cluster.Spec.Port = 0
	svc := BuildClientService(cluster)

	if svc.Spec.Ports[0].Port != 6379 {
		t.Errorf("port = %d, want 6379", svc.Spec.Ports[0].Port)
	}
	if svc.Spec.Ports[0].TargetPort.IntValue() != 6379 {
		t.Errorf("targetPort = %d, want 6379", svc.Spec.Ports[0].TargetPort.IntValue())
	}
}

// ============================================================================
// 新增字段测试（Phase P0/P1）
// ============================================================================

func TestBuildShardStatefulSetScheduling(t *testing.T) {
	cluster := newTestCluster()
	cluster.Spec.NodeSelector = map[string]string{"disktype": "ssd"}
	cluster.Spec.Tolerations = []corev1.Toleration{{Key: "foo", Operator: corev1.TolerationOpExists}}
	cluster.Spec.Affinity = &corev1.Affinity{
		NodeAffinity: &corev1.NodeAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
				NodeSelectorTerms: []corev1.NodeSelectorTerm{
					{MatchExpressions: []corev1.NodeSelectorRequirement{
						{Key: "x", Operator: corev1.NodeSelectorOpExists},
					}},
				},
			},
		},
	}
	cluster.Spec.TopologySpreadConstraints = []corev1.TopologySpreadConstraint{
		{MaxSkew: 1, TopologyKey: "kubernetes.io/hostname", WhenUnsatisfiable: corev1.DoNotSchedule},
	}
	cluster.Spec.ServiceAccountName = "tendis-sa"

	sts := BuildShardStatefulSet(cluster, 0)
	ps := sts.Spec.Template.Spec

	if ps.NodeSelector["disktype"] != "ssd" {
		t.Errorf("NodeSelector lost: %v", ps.NodeSelector)
	}
	if len(ps.Tolerations) != 1 || ps.Tolerations[0].Key != "foo" {
		t.Errorf("Tolerations lost: %v", ps.Tolerations)
	}
	if ps.Affinity == nil || ps.Affinity.NodeAffinity == nil {
		t.Error("Affinity lost")
	}
	if len(ps.TopologySpreadConstraints) != 1 {
		t.Errorf("TSC lost: %v", ps.TopologySpreadConstraints)
	}
	if ps.ServiceAccountName != "tendis-sa" {
		t.Errorf("ServiceAccountName = %q", ps.ServiceAccountName)
	}
}

func TestBuildShardStatefulSetSecurityContext(t *testing.T) {
	cluster := newTestCluster()
	runAsNonRoot := true
	fsGroup := int64(2000)
	runAsUser := int64(1000)
	cluster.Spec.PodSecurityContext = &corev1.PodSecurityContext{
		RunAsNonRoot: &runAsNonRoot,
		FSGroup:      &fsGroup,
	}
	cluster.Spec.SecurityContext = &corev1.SecurityContext{
		RunAsUser: &runAsUser,
	}

	sts := BuildShardStatefulSet(cluster, 0)
	if sts.Spec.Template.Spec.SecurityContext == nil ||
		sts.Spec.Template.Spec.SecurityContext.FSGroup == nil ||
		*sts.Spec.Template.Spec.SecurityContext.FSGroup != 2000 {
		t.Error("PodSecurityContext.FSGroup lost")
	}
	c := sts.Spec.Template.Spec.Containers[0]
	if c.SecurityContext == nil || c.SecurityContext.RunAsUser == nil || *c.SecurityContext.RunAsUser != 1000 {
		t.Error("container SecurityContext.RunAsUser lost")
	}
}

func TestBuildShardStatefulSetAdditionalLabelsAnnotations(t *testing.T) {
	cluster := newTestCluster()
	cluster.Spec.AdditionalLabels = map[string]string{"team": "infra"}
	cluster.Spec.AdditionalAnnotations = map[string]string{"owner": "sre"}

	sts := BuildShardStatefulSet(cluster, 0)
	if sts.Labels["team"] != "infra" {
		t.Errorf("additional label not merged: %v", sts.Labels)
	}
	if sts.Annotations["owner"] != "sre" {
		t.Errorf("additional annotation not merged: %v", sts.Annotations)
	}
	if sts.Spec.Template.Labels["team"] != "infra" {
		t.Error("additional label not propagated to PodTemplate")
	}
	// Selector 必须稳定，不含用户 label
	if _, ok := sts.Spec.Selector.MatchLabels["team"]; ok {
		t.Error("selector MUST NOT contain user-provided label")
	}
}

func TestClusterSelectorLabelsStable(t *testing.T) {
	cluster := newTestCluster()
	cluster.Spec.AdditionalLabels = map[string]string{"team": "infra"}
	sel := ClusterSelectorLabels(cluster)
	if _, ok := sel["team"]; ok {
		t.Error("ClusterSelectorLabels must not contain user labels")
	}
	if sel[LabelClusterName] != "test-cache" {
		t.Errorf("cluster label missing: %v", sel)
	}
}

func TestBuildConfigMapForbiddenKey(t *testing.T) {
	cluster := newTestCluster()
	cluster.Spec.CustomConfig = map[string]string{
		"cluster-enabled": "false", // forbidden
		"maxclients":      "20000",
	}
	cm := BuildConfigMap(cluster)
	conf := cm.Data["tendisplus.conf"]

	// forbidden 应被丢弃；builtin 的 "cluster-enabled true" 仍在
	if strings.Contains(conf, "cluster-enabled false") {
		t.Error("forbidden key should be dropped, but appears in config")
	}
	if !strings.Contains(conf, "cluster-enabled true") {
		t.Error("builtin cluster-enabled true missing")
	}
	if !strings.Contains(conf, "maxclients 20000") {
		t.Error("allowed custom key missing")
	}
}

func TestBuildConfigMapCustomConfigStable(t *testing.T) {
	cluster := newTestCluster()
	cluster.Spec.CustomConfig = map[string]string{
		"b": "1",
		"a": "2",
		"c": "3",
	}
	out1 := BuildConfigMap(cluster).Data["tendisplus.conf"]
	for i := 0; i < 5; i++ {
		out2 := BuildConfigMap(cluster).Data["tendisplus.conf"]
		if out1 != out2 {
			t.Fatalf("ConfigMap output not deterministic across runs")
		}
	}
}

func TestPVCNameScheme(t *testing.T) {
	cluster := newTestCluster()
	name := PVCName(cluster, 2, 1)
	want := "tendis-data-test-cache-shard-2-1"
	if name != want {
		t.Errorf("PVCName = %q, want %q", name, want)
	}
}

func TestBuildShardPodDisruptionBudgetDefault(t *testing.T) {
	cluster := newTestCluster()
	pdb := BuildShardPodDisruptionBudget(cluster, 0)

	if pdb.Name != "test-cache-shard-0" {
		t.Errorf("pdb name = %q", pdb.Name)
	}
	if pdb.Spec.Selector.MatchLabels[LabelShardIndex] != "0" {
		t.Errorf("selector = %v", pdb.Spec.Selector.MatchLabels)
	}
	if pdb.Spec.MaxUnavailable == nil || pdb.Spec.MaxUnavailable.IntValue() != 1 {
		t.Errorf("MaxUnavailable default = %v, want 1", pdb.Spec.MaxUnavailable)
	}
	if pdb.Spec.MinAvailable != nil {
		t.Error("MinAvailable should be nil when using default")
	}
}

func TestBuildShardPodDisruptionBudgetMinAvailable(t *testing.T) {
	cluster := newTestCluster()
	v := intstr.FromInt(2)
	cluster.Spec.PodDisruptionBudget = &v1alpha1.PodDisruptionBudgetSpec{
		MinAvailable: &v,
	}
	pdb := BuildShardPodDisruptionBudget(cluster, 0)
	if pdb.Spec.MinAvailable == nil || pdb.Spec.MinAvailable.IntValue() != 2 {
		t.Errorf("MinAvailable = %v, want 2", pdb.Spec.MinAvailable)
	}
	if pdb.Spec.MaxUnavailable != nil {
		t.Error("MaxUnavailable should be nil when MinAvailable is set")
	}
}

func TestStorageKeepAfterDelete(t *testing.T) {
	cluster := newTestCluster()
	cluster.Spec.Storage = &v1alpha1.TendisStorage{
		Size:            resource.MustParse("1Gi"),
		KeepAfterDelete: true,
	}
	// 字段是纯数据，主要验证 DeepCopy 不丢
	cp := cluster.Spec.Storage.DeepCopy()
	if !cp.KeepAfterDelete {
		t.Error("KeepAfterDelete lost on DeepCopy")
	}
}

func TestStatefulSetPodTemplateSecurityContextNil(t *testing.T) {
	cluster := newTestCluster()
	sts := BuildShardStatefulSet(cluster, 0)
	// 默认情况下 PodSecurityContext 应为 nil
	if sts.Spec.Template.Spec.SecurityContext != nil {
		t.Error("PodSecurityContext should be nil when not configured")
	}
	if sts.Spec.Template.Spec.Containers[0].SecurityContext != nil {
		t.Error("container SecurityContext should be nil when not configured")
	}
}

func TestShardStatefulSetManagedByLabel(t *testing.T) {
	cluster := newTestCluster()
	sts := BuildShardStatefulSet(cluster, 0)
	if sts.Labels[LabelManagedBy] != ManagedByValue {
		t.Errorf("%s = %q, want %q", LabelManagedBy, sts.Labels[LabelManagedBy], ManagedByValue)
	}
}

// appsv1 is imported elsewhere; silence unused in this block
var _ = appsv1.StatefulSet{}
