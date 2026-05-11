# Tendis Operator

Kubernetes Operator for managing [TendisPlus](https://github.com/Tencent/Tendis) clusters.

## 项目结构

```
tendis-operator/
├── apis/v1alpha1/       # TendisCluster CRD 类型定义
├── pkg/
│   ├── controller/      # Reconciler（集群生命周期管理）
│   └── translator/      # K8s 资源模板（StatefulSet/Service/ConfigMap）
├── cmd/manager/         # Operator 入口
├── deploy/
│   ├── crds/            # CRD YAML（controller-gen 生成）
│   ├── rbac/            # RBAC 权限
│   ├── operator.yaml    # Operator Deployment
│   └── example-cluster.yaml  # 使用示例
└── docker/
    └── Dockerfile.tendisplus  # Tendis 容器镜像
```

## 快速开始

### 1. 构建 Tendis 镜像

```bash
cp tendisplus-2.8.3-rocksdb-v8.5.3.tgz docker/
docker build -t your-registry/tendisplus:2.8.3 -f docker/Dockerfile.tendisplus docker/
docker push your-registry/tendisplus:2.8.3
```

### 2. 部署 Operator

```bash
# 安装 CRD
kubectl apply -f deploy/crds/

# 安装 RBAC 和 Operator
kubectl apply -f deploy/rbac/rbac.yaml
kubectl apply -f deploy/operator.yaml
```

### 3. 创建 Tendis 集群

```bash
kubectl apply -f deploy/example-cluster.yaml

# 观察状态
kubectl get tendiscluster -w
```

## CRD 说明

```yaml
apiVersion: tendis.io/v1alpha1
kind: TendisCluster
spec:
  shardCount: 3        # 分片数（≥3）
  replicaCount: 2      # 每分片副本数（含主，1=无从）
  image: tendisplus:2.8.3
  port: 6379
  resources: {}        # CPU/内存
  storage:             # 持久化（可选，不配则用 emptyDir）
    storageClassName: local-path
    size: 10Gi
  customConfig:        # 额外 tendisplus.conf 配置
    rocks.blockcachemb: "1024"
  passwordSecret:      # 密码 Secret 引用（可选）
    name: tendis-password
    key: password
```

## Reconcile 流程

1. 创建 ConfigMap（tendisplus.conf）
2. 创建 Headless Service（Pod 间 DNS + Gossip）
3. 创建 Client Service（业务访问入口）
4. 为每个分片创建 StatefulSet
5. 清理多余分片（缩容）
6. 集群初始化（go-redis 直连 → CLUSTER MEET / ADDSLOTS / REPLICATE）
7. 更新 Status
