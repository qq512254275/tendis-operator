package integration

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	v1alpha1 "tendis-operator/apis/v1alpha1"
	"tendis-operator/pkg/controller"
)

var (
	k8sClient  client.Client
	testEnv    *envtest.Environment
	ctx        context.Context
	cancel     context.CancelFunc
	testScheme = runtime.NewScheme()
)

func TestMain(m *testing.M) {
	ctrl.SetLogger(zap.New(zap.UseDevMode(true)))

	_ = clientgoscheme.AddToScheme(testScheme)
	_ = v1alpha1.AddToScheme(testScheme)

	crdPath, _ := filepath.Abs("../../deploy/crds")
	testEnv = &envtest.Environment{
		CRDDirectoryPaths: []string{crdPath},
		Scheme:            testScheme,
	}

	cfg, err := testEnv.Start()
	if err != nil {
		panic("failed to start envtest: " + err.Error())
	}

	k8sClient, err = client.New(cfg, client.Options{Scheme: testScheme})
	if err != nil {
		panic("failed to create client: " + err.Error())
	}

	ctx, cancel = context.WithCancel(context.Background())

	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme: testScheme,
	})
	if err != nil {
		panic("failed to create manager: " + err.Error())
	}

	err = (&controller.TendisClusterReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Log:      ctrl.Log.WithName("test").WithName("TendisCluster"),
		Recorder: mgr.GetEventRecorderFor("test"),
	}).SetupWithManager(mgr)
	if err != nil {
		panic("failed to setup controller: " + err.Error())
	}

	go func() {
		if err := mgr.Start(ctx); err != nil {
			panic("failed to start manager: " + err.Error())
		}
	}()

	// Wait for informer cache sync (deterministic, not time-based)
	if !mgr.GetCache().WaitForCacheSync(ctx) {
		panic("failed to sync informer caches")
	}

	code := m.Run()

	cancel()
	_ = testEnv.Stop()
	os.Exit(code)
}
