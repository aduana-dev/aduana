package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync/atomic"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
)

const (
	leaseName      = "aduana-agent"
	leaseNamespace = "aduana-system"
	// A crashed leader is replaced within about leaseDuration. One that shuts down cleanly
	// releases the lease, so a standby takes over within retryPeriod.
	leaseDuration = 15 * time.Second
	renewDeadline = 10 * time.Second
	retryPeriod   = 2 * time.Second
	// How long a leader that lost the lease waits for its work to stop before exiting.
	stepDownGrace = 5 * time.Second
)

var errLostLease = errors.New("lost the leader lease")

// lead runs work only while this pod holds the agent's lease, so that of several replicas
// exactly one enrolls, connects to the platform and applies bundles. The others wait.
//
// A leader that loses the lease returns errLostLease and the process exits: starting
// again as a standby is simpler and safer than unwinding every goroutine work started.
func lead(ctx context.Context, cs kubernetes.Interface, work func(context.Context) error) error {
	id := os.Getenv("POD_NAME")
	if id == "" {
		var err error
		if id, err = os.Hostname(); err != nil {
			return err
		}
	}
	// A manifest from before 0.11.0 has no permission on leases. It also runs one replica,
	// so running unelected is safe until the manifest is applied again.
	if _, err := cs.CoordinationV1().Leases(leaseNamespace).Get(ctx, leaseName, metav1.GetOptions{}); apierrors.IsForbidden(err) {
		slog.WarnContext(ctx, "no permission on leases; running without leader election. Apply the install manifest again to run more than one replica")
		return work(ctx)
	}
	lock := &resourcelock.LeaseLock{
		LeaseMeta:  metav1.ObjectMeta{Name: leaseName, Namespace: leaseNamespace},
		Client:     cs.CoordinationV1(),
		LockConfig: resourcelock.ResourceLockConfig{Identity: id},
	}
	// Run returns once leadership ends, or on shutdown while standing by.
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var leading atomic.Bool
	done := make(chan error, 1)
	elector, err := leaderelection.NewLeaderElector(leaderelection.LeaderElectionConfig{
		Name: leaseName, Lock: lock,
		LeaseDuration: leaseDuration, RenewDeadline: renewDeadline, RetryPeriod: retryPeriod,
		ReleaseOnCancel: true,
		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: func(ctx context.Context) {
				leading.Store(true)
				slog.InfoContext(ctx, "leading", "pod", id)
				done <- work(ctx)
				cancel() // Work that ends on its own gives up the lease too.
			},
			OnStoppedLeading: func() {},
			OnNewLeader: func(leader string) {
				if leader != id {
					slog.InfoContext(ctx, "standing by", "leader", leader)
				}
			},
		},
	})
	if err != nil {
		return err
	}
	elector.Run(runCtx)
	if !leading.Load() {
		return ctx.Err()
	}
	var workErr error
	select {
	case workErr = <-done:
	case <-time.After(stepDownGrace):
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if workErr != nil && !errors.Is(workErr, context.Canceled) {
		return workErr
	}
	return errLostLease
}
