package webhook

import (
	"context"
	"strings"
	"testing"

	v1alpha1 "tendis-operator/apis/v1alpha1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func baseCluster() *v1alpha1.TendisCluster {
	return &v1alpha1.TendisCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "tc", Namespace: "default"},
		Spec: v1alpha1.TendisClusterSpec{
			ShardCount:   3,
			ReplicaCount: 2,
			Image:        "tendisplus:2.8.3",
			Port:         6379,
		},
	}
}

func TestValidateCreate_Valid(t *testing.T) {
	v := &Validator{}
	_, err := v.ValidateCreate(context.Background(), baseCluster())
	if err != nil {
		t.Fatalf("expected valid, got %v", err)
	}
}

func TestValidateCreate_ShardCountTooSmall(t *testing.T) {
	v := &Validator{}
	tc := baseCluster()
	tc.Spec.ShardCount = 2
	_, err := v.ValidateCreate(context.Background(), tc)
	if err == nil || !strings.Contains(err.Error(), "shardCount") {
		t.Fatalf("expected shardCount error, got %v", err)
	}
}

func TestValidateCreate_ReplicaCountOutOfRange(t *testing.T) {
	v := &Validator{}
	tc := baseCluster()
	tc.Spec.ReplicaCount = 6
	_, err := v.ValidateCreate(context.Background(), tc)
	if err == nil || !strings.Contains(err.Error(), "replicaCount") {
		t.Fatalf("expected replicaCount error, got %v", err)
	}
}

func TestValidateCreate_MissingImage(t *testing.T) {
	v := &Validator{}
	tc := baseCluster()
	tc.Spec.Image = ""
	_, err := v.ValidateCreate(context.Background(), tc)
	if err == nil || !strings.Contains(err.Error(), "image") {
		t.Fatalf("expected image required error, got %v", err)
	}
}

func TestValidateCreate_ForbiddenCustomConfigKey(t *testing.T) {
	v := &Validator{}
	tc := baseCluster()
	tc.Spec.CustomConfig = map[string]string{"cluster-enabled": "false"}
	_, err := v.ValidateCreate(context.Background(), tc)
	if err == nil || !strings.Contains(err.Error(), "customConfig") {
		t.Fatalf("expected customConfig forbidden error, got %v", err)
	}
}

func TestValidateCreate_PDBMutuallyExclusive(t *testing.T) {
	v := &Validator{}
	tc := baseCluster()
	a := intstr.FromInt(1)
	b := intstr.FromInt(1)
	tc.Spec.PodDisruptionBudget = &v1alpha1.PodDisruptionBudgetSpec{
		MinAvailable:   &a,
		MaxUnavailable: &b,
	}
	_, err := v.ValidateCreate(context.Background(), tc)
	if err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("expected mutual exclusive error, got %v", err)
	}
}

func TestValidateCreate_MaxConcurrentReconcilesTooLarge(t *testing.T) {
	v := &Validator{}
	tc := baseCluster()
	tc.Spec.MaxConcurrentReconciles = 100
	_, err := v.ValidateCreate(context.Background(), tc)
	if err == nil || !strings.Contains(err.Error(), "maxConcurrentReconciles") {
		t.Fatalf("expected maxConcurrentReconciles error, got %v", err)
	}
}

func TestValidateUpdate_PortImmutable(t *testing.T) {
	v := &Validator{}
	old := baseCluster()
	old.Spec.Port = 6379
	newObj := baseCluster()
	newObj.Spec.Port = 7000
	_, err := v.ValidateUpdate(context.Background(), old, newObj)
	if err == nil || !strings.Contains(err.Error(), "port") {
		t.Fatalf("expected port immutable error, got %v", err)
	}
}

func TestValidateUpdate_StorageClassImmutable(t *testing.T) {
	v := &Validator{}
	sc1 := "sc-a"
	sc2 := "sc-b"
	old := baseCluster()
	old.Spec.Storage = &v1alpha1.TendisStorage{StorageClassName: &sc1}
	newObj := baseCluster()
	newObj.Spec.Storage = &v1alpha1.TendisStorage{StorageClassName: &sc2}
	_, err := v.ValidateUpdate(context.Background(), old, newObj)
	if err == nil || !strings.Contains(err.Error(), "storageClassName") {
		t.Fatalf("expected storageClassName immutable error, got %v", err)
	}
}

func TestValidateUpdate_ValidChange(t *testing.T) {
	v := &Validator{}
	old := baseCluster()
	newObj := baseCluster()
	newObj.Spec.ReplicaCount = 3 // scale-out 允许
	if _, err := v.ValidateUpdate(context.Background(), old, newObj); err != nil {
		t.Fatalf("scale-out should be allowed, got %v", err)
	}
}

func TestValidateDelete_NoOp(t *testing.T) {
	v := &Validator{}
	if _, err := v.ValidateDelete(context.Background(), baseCluster()); err != nil {
		t.Fatalf("ValidateDelete should be no-op, got %v", err)
	}
}

func TestValidateWrongType(t *testing.T) {
	v := &Validator{}
	_, err := v.ValidateCreate(context.Background(), &v1alpha1.TendisClusterList{})
	if err == nil {
		t.Fatal("expected BadRequest for wrong type, got nil")
	}
}

func TestPtrStrEqual(t *testing.T) {
	a := "x"
	b := "x"
	c := "y"
	cases := []struct {
		a, b *string
		want bool
	}{
		{nil, nil, true},
		{&a, nil, false},
		{nil, &b, false},
		{&a, &b, true},
		{&a, &c, false},
	}
	for i, tc := range cases {
		if got := ptrStrEqual(tc.a, tc.b); got != tc.want {
			t.Errorf("case %d: got %v want %v", i, got, tc.want)
		}
	}
}
