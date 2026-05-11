package translator

import (
	"fmt"
	"strings"

	v1alpha1 "tendis-operator/apis/v1alpha1"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

const (
	LabelClusterName = "tendis.io/cluster"
	LabelShardIndex  = "tendis.io/shard"
	LabelRole        = "tendis.io/role"

	dataVolumeName = "tendis-data"
	dataMountPath  = "/data"
	confVolumeName = "tendis-conf"
	confMountPath  = "/conf"
)

func ClusterLabels(cluster *v1alpha1.TendisCluster) map[string]string {
	return map[string]string{
		LabelClusterName: cluster.Name,
	}
}

func ShardLabels(cluster *v1alpha1.TendisCluster, shardIndex int32) map[string]string {
	labels := ClusterLabels(cluster)
	labels[LabelShardIndex] = fmt.Sprintf("%d", shardIndex)
	return labels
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

// BuildConfigMap 构建 tendisplus.conf ConfigMap
func BuildConfigMap(cluster *v1alpha1.TendisCluster) *corev1.ConfigMap {
	port := cluster.Spec.Port
	if port == 0 {
		port = 6379
	}

	var lines []string
	lines = append(lines,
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
	)

	for k, v := range cluster.Spec.CustomConfig {
		lines = append(lines, fmt.Sprintf("%s %s", k, v))
	}

	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ConfigMapName(cluster),
			Namespace: cluster.Namespace,
			Labels:    ClusterLabels(cluster),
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
		Resources: cluster.Spec.Resources,
	}

	// 密码环境变量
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

	podTemplate := corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{Labels: labels},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{container},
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
		},
	}

	if cluster.Spec.ImagePullSecret != "" {
		podTemplate.Spec.ImagePullSecrets = []corev1.LocalObjectReference{
			{Name: cluster.Spec.ImagePullSecret},
		}
	}

	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: cluster.Namespace,
			Labels:    labels,
		},
		Spec: appsv1.StatefulSetSpec{
			Replicas:             &replicas,
			Selector:             &metav1.LabelSelector{MatchLabels: labels},
			ServiceName:          HeadlessServiceName(cluster),
			Template:             podTemplate,
			PodManagementPolicy:  appsv1.ParallelPodManagement,
			RevisionHistoryLimit: &historyLimit,
		},
	}

	// 持久化存储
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
		podTemplate.Spec.Volumes = append(podTemplate.Spec.Volumes, corev1.Volume{
			Name:         dataVolumeName,
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		})
		sts.Spec.Template = podTemplate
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
			Name:      HeadlessServiceName(cluster),
			Namespace: cluster.Namespace,
			Labels:    ClusterLabels(cluster),
		},
		Spec: corev1.ServiceSpec{
			Ports: []corev1.ServicePort{
				{Name: "tendis", Port: port, TargetPort: intstr.FromInt(int(port)), Protocol: corev1.ProtocolTCP},
				{Name: "bus", Port: busPort, TargetPort: intstr.FromInt(int(busPort)), Protocol: corev1.ProtocolTCP},
			},
			Selector:                ClusterLabels(cluster),
			ClusterIP:               corev1.ClusterIPNone,
			Type:                    corev1.ServiceTypeClusterIP,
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
			Name:      ClientServiceName(cluster),
			Namespace: cluster.Namespace,
			Labels:    ClusterLabels(cluster),
		},
		Spec: corev1.ServiceSpec{
			Ports: []corev1.ServicePort{
				{Name: "tendis", Port: port, TargetPort: intstr.FromInt(int(port)), Protocol: corev1.ProtocolTCP},
			},
			Selector: ClusterLabels(cluster),
			Type:     corev1.ServiceTypeClusterIP,
		},
	}
}
