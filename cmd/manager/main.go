package main

import (
	"flag"
	"os"
	"time"

	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/palindrom615/flux-buildkit-controller/api/v1alpha1"
	"github.com/palindrom615/flux-buildkit-controller/internal/artifact"
	"github.com/palindrom615/flux-buildkit-controller/internal/builder"
	"github.com/palindrom615/flux-buildkit-controller/internal/controller"
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(sourcev1.AddToScheme(scheme))
	utilruntime.Must(v1alpha1.AddToScheme(scheme))
}

func main() {
	var (
		metricsAddr          string
		probeAddr            string
		enableLeaderElection bool
		buildkitAddr         string
		buildkitServerName   string
		buildkitCACert       string
		buildkitClientCert   string
		buildkitClientKey    string
		sourceHostOverride   string
		requeueDependency    time.Duration
	)

	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "The address the metric endpoint binds to.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false, "Enable leader election for controller manager.")
	flag.StringVar(&buildkitAddr, "buildkit-address", "", "Default buildkitd daemon address (e.g. tcp://buildkitd.buildkit.svc.cluster.local:1234).")
	flag.StringVar(&buildkitServerName, "buildkit-server-name", "", "Default TLS SNI server name for buildkitd.")
	flag.StringVar(&buildkitCACert, "buildkit-ca-cert", "", "Path to default CA certificate for buildkitd TLS.")
	flag.StringVar(&buildkitClientCert, "buildkit-client-cert", "", "Path to default client certificate for buildkitd mTLS.")
	flag.StringVar(&buildkitClientKey, "buildkit-client-key", "", "Path to default client key for buildkitd mTLS.")
	flag.StringVar(&sourceHostOverride, "source-controller-host-override", os.Getenv("SOURCE_CONTROLLER_LOCALHOST"), "Override host in Flux artifact URLs (for local development).")
	flag.DurationVar(&requeueDependency, "requeue-dependency", 30*time.Second, "Requeue interval when a Flux source artifact is not ready yet.")

	opts := zap.Options{
		Development: false,
	}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme: scheme,
		Metrics: metricsserver.Options{
			BindAddress: metricsAddr,
		},
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "flux-buildkit-controller.buildkit.contrib.fluxcd.io",
	})
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	reconciler := &controller.ImageBuildReconciler{
		Client:        mgr.GetClient(),
		Scheme:        mgr.GetScheme(),
		EventRecorder: mgr.GetEventRecorder("flux-buildkit-controller"),
		Fetcher:       artifact.NewFetcher(sourceHostOverride),
		Builder: builder.NewBuildKitBuilder(builder.DefaultConfig{
			Address:        buildkitAddr,
			ServerName:     buildkitServerName,
			CACertPath:     buildkitCACert,
			ClientCertPath: buildkitClientCert,
			ClientKeyPath:  buildkitClientKey,
		}),
		RequeueDependency: requeueDependency,
	}

	if err := reconciler.SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "ImageBuild")
		os.Exit(1)
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting flux-buildkit-controller", "defaultBuildkitAddress", buildkitAddr)
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}
