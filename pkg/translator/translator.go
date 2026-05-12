package translator

import (
	"fmt"
	"sort"
	"strings"

	v1alpha1 "tendis-operator/apis/v1alpha1"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

const (
	LabelClusterName = "tendis.io/cluster"
	LabelShardIndex  = "tendis.io/shard"
	LabelManagedBy   = "app.kubernetes.io/managed-by"
	ManagedByValue   = "tendis-operator"

	dataVolumeName = "tendis-data"
	dataMountPath  = "/data"
	confVolumeName = "tendis-conf"
	confMountPath  = "/conf"
)

// PVCName 返回分片 Pod 对应的数据 PVC 名。
// 规则与 StatefulSet VolumeClaimTemplates 一致：<vct>-<sts>-<ord>
func PVCName(cluster *v1alpha1.TendisCluster, shardIndex, ordinal int32) string {
	return fmt.Sprintf("%s-%s-%d", dataVolumeName, ShardStatefulSetName(cluster, shardIndex), ordinal)
}

func ShardPDBName(cluster *v1alpha1.TendisCluster, shardIndex int32) string {
	return fmt.Sprintf("%s-shard-%d", cluster.Name, shardIndex)
}

func ClusterLabels(cluster *v1alpha1.TendisCluster) map[string]string {
	labels := map[string]string{
		LabelClusterName: cluster.Name,
		LabelManagedBy:   ManagedByValue,
	}
	return mergeMaps(labels, cluster.Spec.AdditionalLabels)
}

func ShardLabels(cluster *v1alpha1.TendisCluster, shardIndex int32) map[string]string {
	labels := map[string]string{
		LabelClusterName: cluster.Name,
		LabelShardIndex:  fmt.Sprintf("%d", shardIndex),
		LabelManagedBy:   ManagedByValue,
	}
	return mergeMaps(labels, cluster.Spec.AdditionalLabels)
}

// shardSelectorLabels 返回用于 StatefulSet/PDB selector 的稳定标签集合。
// 不能包含用户自定义 AdditionalLabels，以避免用户修改后 selector 不可变。
func shardSelectorLabels(cluster *v1alpha1.TendisCluster, shardIndex int32) map[string]string {
	return map[string]string{
		LabelClusterName: cluster.Name,
		LabelShardIndex:  fmt.Sprintf("%d", shardIndex),
	}
}

// clusterSelectorLabels 返回 Service selector 使用的稳定标签集合。
func clusterSelectorLabels(cluster *v1alpha1.TendisCluster) map[string]string {
	return map[string]string{
		LabelClusterName: cluster.Name,
	}
}

// ClusterSelectorLabels 导出版本供 reconciler 使用。
func ClusterSelectorLabels(cluster *v1alpha1.TendisCluster) map[string]string {
	return clusterSelectorLabels(cluster)
}

func mergeMaps(base map[string]string, extras ...map[string]string) map[string]string {
	out := make(map[string]string, len(base))
	for k, v := range base {
		out[k] = v
	}
	for _, m := range extras {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

// annotationsFor 构建受管资源的 annotations（只含用户附加的，避免污染 metadata）。
func annotationsFor(cluster *v1alpha1.TendisCluster) map[string]string {
	if len(cluster.Spec.AdditionalAnnotations) == 0 {
		return nil
	}
	out := make(map[string]string, len(cluster.Spec.AdditionalAnnotations))
	for k, v := range cluster.Spec.AdditionalAnnotations {
		out[k] = v
	}
	return out
}

func ShardStatefulSetName(cluster *v1alpha1.TendisCluster, shardIndex int32) string {
	return fmt.Sprintf("%s-shard-%d", cluster.Name, shardIndex)
}

func HeadlessServiceName(cluster *v1alpha1.TendisCluster) string {
	return fmt.Sprintf("%s-headless", cluster.Name)
}

func ClientServiceName(cluster *v1alpha1.TendisCluster) string {
	return cluster.Name
}

func ConfigMapName(cluster *v1alpha1.TendisCluster) string {
	return fmt.Sprintf("%s-config", cluster.Name)
}

// ForbiddenCustomConfigKeys 是 customConfig 不允许覆盖的关键项（由 operator 统一管理）。
var ForbiddenCustomConfigKeys = map[string]struct{}{
	"cluster-enabled":     {},
	"cluster-config-file": {},
	"bind":                {},
	"daemon":              {},
	"dir":                 {},
}

// BuildConfigMap 构建 tendisplus.conf ConfigMap
func BuildConfigMap(cluster *v1alpha1.TendisCluster) *corev1.ConfigMap {
	port := cluster.Spec.Port
	if port == 0 {
		port = 6379
	}

	lines := []string{
		fmt.Sprintf("port %d", port),
		"bind 0.0.0.0",
		"daemon off",
		"loglevel notice",
		"logdir /data/log",
		"dumpdir /data/dump",
		"dir /data/db",
		"slowlog /data/log/slowlog",
		"cluster-enabled true",
		"cluster-config-file /data/nodes.conf",
		"cluster-node-timeout 5000",
	}

	// 对用户自定义 config 进行稳定排序，避免 map 顺序抖动导致 ConfigMap 不停重写。
	keys := make([]string, 0, len(cluster.Spec.CustomConfig))
	for k := range cluster.Spec.CustomConfig {
		if _, forbidden := ForbiddenCustomConfigKeys[k]; forbidden {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		lines = append(lines, fmt.Sprintf("%s %s", k, cluster.Spec.CustomConfig[k]))
	}

	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:        ConfigMapName(cluster),
			Namespace:   cluster.Namespace,
			Labels:      ClusterLabels(cluster),
			Annotations: annotationsFor(cluster),
		},
		Data: map[string]string{
			"tendisplus.conf": strings.Join(lines, "\n"),
		},
	}
}

// BuildShardStatefulSet 构建单个分片的 StatefulSet
func BuildShardStatefulSet(cluster *v1alpha1.TendisCluster, shardIndex int32) *appsv1.StatefulSet {
	name := ShardStatefulSetName(cluster, shardIndex)
	labels := ShardLabels(cluster, shardIndex)
	selectorLabels := shardSelectorLabels(cluster, shardIndex)
	replicas := cluster.Spec.ReplicaCount
	historyLimit := int32(1)

	port := cluster.Spec.Port
	if port == 0 {
		port = 6379
	}
	busPort := port + 10000

	container := corev1.Container{
		Name:  "tendis",
		Image: cluster.Spec.Image,
		Ports: []corev1.ContainerPort{
			{Name: "tendis", ContainerPort: port, Protocol: corev1.ProtocolTCP},
			{Name: "bus", ContainerPort: busPort, Protocol: corev1.ProtocolTCP},
		},
		Command: []string{"tendisplus", "/conf/tendisplus.conf"},
		VolumeMounts: []corev1.VolumeMount{
			{Name: dataVolumeName, MountPath: dataMountPath},
			{Name: confVolumeName, MountPath: confMountPath},
		},
		ReadinessProbe: &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt(int(port))},
			},
			InitialDelaySeconds: 5,
			PeriodSeconds:       5,
			TimeoutSeconds:      3,
		},
		LivenessProbe: &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt(int(port))},
			},
			InitialDelaySeconds: 15,
			PeriodSeconds:       10,
			TimeoutSeconds:      3,
		},
		Resources:       cluster.Spec.Resources,
		SecurityContext: cluster.Spec.SecurityContext,
	}

	if cluster.Spec.PasswordSecret != nil {
		key := cluster.Spec.PasswordSecret.Key
		if key == "" {
			key = "password"
		}
		container.Env = append(container.Env, corev1.EnvVar{
			Name: "TENDIS_PASSWORD",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: cluster.Spec.PasswordSecret.Name},
					Key:                  key,
				},
			},
		})
	}

	podSpec := corev1.PodSpec{
		Containers:                []corev1.Container{container},
		NodeSelector:              cluster.Spec.NodeSelector,
		Tolerations:               cluster.Spec.Tolerations,
		Affinity:                  cluster.Spec.Affinity,
		TopologySpreadConstraints: cluster.Spec.TopologySpreadConstraints,
		SecurityContext:           cluster.Spec.PodSecurityContext,
		ServiceAccountName:        cluster.Spec.ServiceAccountName,
		Volumes: []corev1.Volume{
			{
				Name: confVolumeName,
				VolumeSource: corev1.VolumeSource{
					ConfigMap: &corev1.ConfigMapVolumeSource{
						LocalObjectReference: corev1.LocalObjectReference{Name: ConfigMapName(cluster)},
					},
				},
			},
		},
	}
	if cluster.Spec.ImagePullSecret != "" {
		podSpec.ImagePullSecrets = []corev1.LocalObjectReference{
			{Name: cluster.Spec.ImagePullSecret},
		}
	}

	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   cluster.Namespace,
			Labels:      labels,
			Annotations: annotationsFor(cluster),
		},
		Spec: appsv1.StatefulSetSpec{
			Replicas:             &replicas,
			Selector:             &metav1.LabelSelector{MatchLabels: selectorLabels},
			ServiceName:          HeadlessServiceName(cluster),
			PodManagementPolicy:  appsv1.ParallelPodManagement,
			RevisionHistoryLimit: &historyLimit,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels:      labels,
					Annotations: annotationsFor(cluster),
				},
				Spec: podSpec,
			},
		},
	}

	if cluster.Spec.Storage != nil {
		pvc := corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: dataVolumeName, Labels: labels},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				StorageClassName: cluster.Spec.Storage.StorageClassName,
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: cluster.Spec.Storage.Size},
				},
			},
		}
		sts.Spec.VolumeClaimTemplates = []corev1.PersistentVolumeClaim{pvc}
	} else {
		sts.Spec.Template.Spec.Volumes = append(sts.Spec.Template.Spec.Volumes, corev1.Volume{
			Name:         dataVolumeName,
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		})
	}

	return sts
}

// BuildHeadlessService 构建 Headless Service
func BuildHeadlessService(cluster *v1alpha1.TendisCluster) *corev1.Service {
	port := cluster.Spec.Port
	if port == 0 {
		port = 6379
	}
	busPort := port + 10000

	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:        HeadlessServiceName(cluster),
			Namespace:   cluster.Namespace,
			Labels:      ClusterLabels(cluster),
			Annotations: annotationsFor(cluster),
		},
		Spec: corev1.ServiceSpec{
			Ports: []corev1.ServicePort{
				{Name: "tendis", Port: port, TargetPort: intstr.FromInt(int(port)), Protocol: corev1.ProtocolTCP},
				{Name: "bus", Port: busPort, TargetPort: intstr.FromInt(int(busPort)), Protocol: corev1.ProtocolTCP},
			},
			Selector:                 clusterSelectorLabels(cluster),
			ClusterIP:                corev1.ClusterIPNone,
			Type:                     corev1.ServiceTypeClusterIP,
			PublishNotReadyAddresses: true,
		},
	}
}

// BuildClientService 构建客户端访问 Service
func BuildClientService(cluster *v1alpha1.TendisCluster) *corev1.Service {
	port := cluster.Spec.Port
	if port == 0 {
		port = 6379
	}

	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:        ClientServiceName(cluster),
			Namespace:   cluster.Namespace,
			Labels:      ClusterLabels(cluster),
			Annotations: annotationsFor(cluster),
		},
		Spec: corev1.ServiceSpec{
			Ports: []corev1.ServicePort{
				{Name: "tendis", Port: port, TargetPort: intstr.FromInt(int(port)), Protocol: corev1.ProtocolTCP},
			},
			Selector: clusterSelectorLabels(cluster),
			Type:     corev1.ServiceTypeClusterIP,
		},
	}
}

// BuildShardPodDisruptionBudget 为单个分片构建 PDB。
// Spec.PodDisruptionBudget 为 nil 时，使用 MaxUnavailable=1 作为默认。
func BuildShardPodDisruptionBudget(cluster *v1alpha1.TendisCluster, shardIndex int32) *policyv1.PodDisruptionBudget {
	labels := ShardLabels(cluster, shardIndex)
	selectorLabels := shardSelectorLabels(cluster, shardIndex)

	pdb := &policyv1.PodDisruptionBudget{
		ObjectMeta: metav1.ObjectMeta{
			Name:        ShardPDBName(cluster, shardIndex),
			Namespace:   cluster.Namespace,
			Labels:      labels,
			Annotations: annotationsFor(cluster),
		},
		Spec: policyv1.PodDisruptionBudgetSpec{
			Selector: &metav1.LabelSelector{MatchLabels: selectorLabels},
		},
	}

	switch {
	case cluster.Spec.PodDisruptionBudget != nil && cluster.Spec.PodDisruptionBudget.MinAvailable != nil:
		v := *cluster.Spec.PodDisruptionBudget.MinAvailable
		pdb.Spec.MinAvailable = &v
	case cluster.Spec.PodDisruptionBudget != nil && cluster.Spec.PodDisruptionBudget.MaxUnavailable != nil:
		v := *cluster.Spec.PodDisruptionBudget.MaxUnavailable
		pdb.Spec.MaxUnavailable = &v
	default:
		def := intstr.FromInt(1)
		pdb.Spec.MaxUnavailable = &def
	}

	return pdb
}
