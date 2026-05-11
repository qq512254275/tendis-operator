package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// ============================================================================
// TendisCluster — Tendis 缓存集群定义
// ============================================================================

// TendisClusterPhase 表示集群生命周期阶段
type TendisClusterPhase string

const (
	ClusterPhasePending      TendisClusterPhase = "Pending"
	ClusterPhaseCreating     TendisClusterPhase = "Creating"
	ClusterPhaseInitializing TendisClusterPhase = "Initializing"
	ClusterPhaseRunning      TendisClusterPhase = "Running"
	ClusterPhaseScaling      TendisClusterPhase = "Scaling"
	ClusterPhaseFailed       TendisClusterPhase = "Failed"
)

// TendisCluster 代表一个 Tendis 缓存集群
//
// +genclient
// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced,shortName=tc,categories=tendis
// +kubebuilder:printcolumn:name="Shards",type="integer",JSONPath=".spec.shardCount",description="Number of shards"
// +kubebuilder:printcolumn:name="Replicas",type="integer",JSONPath=".spec.replicaCount",description="Replicas per shard"
// +kubebuilder:printcolumn:name="Ready",type="integer",JSONPath=".status.readyNodes",description="Ready nodes"
// +kubebuilder:printcolumn:name="Phase",type="string",JSONPath=".status.phase",description="Cluster phase"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:subresource:status
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type TendisCluster struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              TendisClusterSpec   `json:"spec"`
	Status            TendisClusterStatus `json:"status,omitempty"`
}

type TendisClusterSpec struct {
	// 分片数量（每个分片是一个 Tendis Cluster 主节点）
	// +kubebuilder:validation:Minimum=3
	// +kubebuilder:validation:Maximum=1000
	// +kubebuilder:default:=3
	ShardCount int32 `json:"shardCount"`

	// 每个分片的副本数（含主节点），最小为 1 表示无从节点
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=5
	// +kubebuilder:default:=2
	ReplicaCount int32 `json:"replicaCount"`

	// Tendis 容器镜像
	// +kubebuilder:validation:MinLength=1
	Image string `json:"image"`

	// 镜像拉取 Secret
	// +optional
	ImagePullSecret string `json:"imagePullSecret,omitempty"`

	// Tendis 监听端口
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +kubebuilder:default:=6379
	Port int32 `json:"port,omitempty"`

	// 容器资源配置
	// +optional
	Resources corev1.ResourceRequirements `json:"resources,omitempty"`

	// 持久化存储配置
	// +optional
	Storage *TendisStorage `json:"storage,omitempty"`

	// Tendis 额外配置参数（会写入 tendisplus.conf）
	// +optional
	CustomConfig map[string]string `json:"customConfig,omitempty"`

	// 密码（引用 Secret）
	// +optional
	PasswordSecret *PasswordSecretRef `json:"passwordSecret,omitempty"`
}

// TendisStorage 持久化存储配置
type TendisStorage struct {
	// StorageClass 名称
	// +optional
	StorageClassName *string `json:"storageClassName,omitempty"`

	// 存储大小
	Size resource.Quantity `json:"size"`
}

// PasswordSecretRef 密码 Secret 引用
type PasswordSecretRef struct {
	// Secret 名称
	Name string `json:"name"`
	// Secret 中密码字段的 key
	// +kubebuilder:default:="password"
	Key string `json:"key,omitempty"`
}

// TendisClusterStatus 集群状态
type TendisClusterStatus struct {
	// 集群阶段
	// +optional
	Phase TendisClusterPhase `json:"phase,omitempty"`

	// 总节点数
	// +optional
	Nodes int32 `json:"nodes,omitempty"`

	// 就绪节点数
	// +optional
	ReadyNodes int32 `json:"readyNodes,omitempty"`

	// 集群是否就绪
	// +optional
	ClusterOK bool `json:"clusterOK,omitempty"`

	// 各分片状态
	// +optional
	Shards []ShardStatus `json:"shards,omitempty"`

	// 上次同步的 Generation
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// 集群初始化完成时间
	// +optional
	ClusterInitializedTime *metav1.Time `json:"clusterInitializedTime,omitempty"`

	// 状态详细信息
	// +optional
	Message string `json:"message,omitempty"`
}

// ShardStatus 分片状态
type ShardStatus struct {
	// 分片索引
	Index int32 `json:"index"`

	// 主节点 Pod 名
	// +optional
	Master string `json:"master,omitempty"`

	// 从节点 Pod 名列表
	// +optional
	Replicas []string `json:"replicas,omitempty"`

	// 该分片负责的 slot 范围
	// +optional
	Slots string `json:"slots,omitempty"`
}

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type TendisClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata"`
	Items           []TendisCluster `json:"items"`
}
