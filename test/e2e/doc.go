// Package e2e provides end-to-end tests for the Tendis Operator.
//
// These tests require:
//   - A running Kubernetes cluster (kind or real)
//   - The TendisCluster CRD installed
//   - The tendis-operator running (either in-cluster or out-of-cluster)
//   - A Tendis container image accessible from the cluster
//
// Run with:
//
//	KUBECONFIG=~/.kube/config TENDIS_IMAGE=tendisplus:2.8.3 go test -v -timeout 600s ./test/e2e/...
package e2e
