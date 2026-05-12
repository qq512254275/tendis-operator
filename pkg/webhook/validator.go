// Package webhook 提供 TendisCluster 的 validating webhook。
// 主要校验：ShardCount/ReplicaCount 范围、CustomConfig 黑名单、不可变字段。
package webhook

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	v1alpha1 "tendis-operator/apis/v1alpha1"
	"tendis-operator/pkg/translator"
)

// +kubebuilder:webhook:path=/validate-tendis-io-v1alpha1-tendiscluster,mutating=false,failurePolicy=fail,sideEffects=None,groups=tendis.io,resources=tendisclusters,verbs=create;update,versions=v1alpha1,name=vtendiscluster.tendis.io,admissionReviewVersions=v1

// Validator 实现 admission.CustomValidator 接口。
type Validator struct{}

// SetupWithManager 注册 webhook。
func (v *Validator) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr).
		For(&v1alpha1.TendisCluster{}).
		WithValidator(v).
		Complete()
}

var _ admission.CustomValidator = (*Validator)(nil)

// ValidateCreate 在创建时触发。
func (v *Validator) ValidateCreate(_ context.Context, obj runtime.Object) (admission.Warnings, error) {
	tc, ok := obj.(*v1alpha1.TendisCluster)
	if !ok {
		return nil, apierrors.NewBadRequest(fmt.Sprintf("expected TendisCluster, got %T", obj))
	}
	if errs := validateSpec(tc, nil); len(errs) > 0 {
		return nil, apierrors.NewInvalid(
			v1alpha1.SchemeGroupVersion.WithKind("TendisCluster").GroupKind(),
			tc.Name, errs)
	}
	return nil, nil
}

// ValidateUpdate 在更新时触发，同时检查不可变字段。
func (v *Validator) ValidateUpdate(_ context.Context, oldObj, newObj runtime.Object) (admission.Warnings, error) {
	newTC, ok := newObj.(*v1alpha1.TendisCluster)
	if !ok {
		return nil, apierrors.NewBadRequest(fmt.Sprintf("expected TendisCluster, got %T", newObj))
	}
	oldTC, ok := oldObj.(*v1alpha1.TendisCluster)
	if !ok {
		return nil, apierrors.NewBadRequest(fmt.Sprintf("expected TendisCluster, got %T", oldObj))
	}
	if errs := validateSpec(newTC, oldTC); len(errs) > 0 {
		return nil, apierrors.NewInvalid(
			v1alpha1.SchemeGroupVersion.WithKind("TendisCluster").GroupKind(),
			newTC.Name, errs)
	}
	return nil, nil
}

// ValidateDelete 暂不做校验。
func (v *Validator) ValidateDelete(_ context.Context, _ runtime.Object) (admission.Warnings, error) {
	return nil, nil
}

// validateSpec 是核心校验逻辑，单测直接调用。
// old 为 nil 表示创建场景。
func validateSpec(tc *v1alpha1.TendisCluster, old *v1alpha1.TendisCluster) field.ErrorList {
	var errs field.ErrorList
	spec := tc.Spec
	specPath := field.NewPath("spec")

	if spec.ShardCount < 3 {
		errs = append(errs, field.Invalid(specPath.Child("shardCount"), spec.ShardCount,
			"must be at least 3 (Redis/Tendis cluster minimum)"))
	}
	if spec.ShardCount > 1000 {
		errs = append(errs, field.Invalid(specPath.Child("shardCount"), spec.ShardCount,
			"must be at most 1000"))
	}
	if spec.ReplicaCount < 1 {
		errs = append(errs, field.Invalid(specPath.Child("replicaCount"), spec.ReplicaCount,
			"must be at least 1 (master only)"))
	}
	if spec.ReplicaCount > 5 {
		errs = append(errs, field.Invalid(specPath.Child("replicaCount"), spec.ReplicaCount,
			"must be at most 5"))
	}
	if spec.Image == "" {
		errs = append(errs, field.Required(specPath.Child("image"), "image must be set"))
	}
	if spec.Port != 0 && (spec.Port < 1 || spec.Port > 65535) {
		errs = append(errs, field.Invalid(specPath.Child("port"), spec.Port,
			"must be between 1 and 65535"))
	}

	cfgPath := specPath.Child("customConfig")
	for k := range spec.CustomConfig {
		if _, forbidden := translator.ForbiddenCustomConfigKeys[k]; forbidden {
			errs = append(errs, field.Forbidden(cfgPath.Key(k),
				fmt.Sprintf("customConfig key %q is managed by the operator and cannot be overridden", k)))
		}
	}

	if spec.PodDisruptionBudget != nil {
		pdb := spec.PodDisruptionBudget
		if pdb.MinAvailable != nil && pdb.MaxUnavailable != nil {
			errs = append(errs, field.Invalid(specPath.Child("podDisruptionBudget"),
				"both set",
				"minAvailable and maxUnavailable are mutually exclusive"))
		}
	}

	if spec.MaxConcurrentReconciles < 0 || spec.MaxConcurrentReconciles > 32 {
		errs = append(errs, field.Invalid(specPath.Child("maxConcurrentReconciles"),
			spec.MaxConcurrentReconciles,
			"must be between 0 and 32"))
	}

	// 不可变字段：更新时禁止修改 Port 与 Storage.StorageClassName
	if old != nil {
		oldSpec := old.Spec
		if spec.Port != oldSpec.Port && !(spec.Port == 0 || oldSpec.Port == 0) {
			// 两者都显式设置且不等 → 禁止
			errs = append(errs, field.Forbidden(specPath.Child("port"),
				"port is immutable after creation"))
		}
		if spec.Storage != nil && oldSpec.Storage != nil {
			if !ptrStrEqual(spec.Storage.StorageClassName, oldSpec.Storage.StorageClassName) {
				errs = append(errs, field.Forbidden(
					specPath.Child("storage").Child("storageClassName"),
					"storageClassName is immutable after creation"))
			}
		}
	}

	return errs
}

func ptrStrEqual(a, b *string) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

// 显式校验 webhook 符合 controller-runtime webhook 服务器注册要求。
var _ webhook.AdmissionHandler = (*admission.Webhook)(nil)
