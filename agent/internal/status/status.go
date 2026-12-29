// Package status watches aduana workloads and reports what changed.
package status

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"

	agentv1 "aduana/proto/agent/v1"
)

const (
	labelManaged = "aduana.io/managed"
	labelAppID   = "aduana.io/app-id"
	// labelSlot is the blue/green slot of a Deployment and its pods. An app on blue/green
	// runs a Deployment per slot, each reported on its own.
	labelSlot = "aduana.io/slot"
	// labelRevision says which revision a blue/green Deployment runs.
	labelRevision = "aduana.io/revision"
	// The Deployment and the ReplicaSet for its current template share this revision.
	annotationRevision = "deployment.kubernetes.io/revision"
	flushEvery         = 2 * time.Second
	// metricsEvery matches metrics-server's default resolution; polling faster sees no change.
	metricsEvery = 15 * time.Second
)

// usage is what one pod uses right now.
type usage struct{ cpuMilli, memBytes int64 }

// Watcher batches changes, so that a rollout sends a few updates rather than one per pod.
type Watcher struct {
	deployments  cache.Indexer
	statefulSets cache.Indexer // Nil while the agent may not read StatefulSets
	replicaSets  cache.Indexer
	pods         cache.Indexer

	mu    sync.Mutex
	sent  map[string]*agentv1.WorkloadStatus
	usage map[string]usage // by namespace/pod; nil until metrics-server answers
	// claims is how full each claim is, by namespace/claim; nil until the kubelets answer.
	claims map[string]claimUsage
}

// Run watches until ctx ends. send delivers a batch; it fails while disconnected.
func Run(ctx context.Context, cs kubernetes.Interface, w *Watcher, send func([]*agentv1.WorkloadStatus) error) {
	factory := informers.NewSharedInformerFactoryWithOptions(cs, 0, informers.WithTweakListOptions(func(o *metav1.ListOptions) {
		o.LabelSelector = labelManaged + "=true"
	}))
	deployments := factory.Apps().V1().Deployments().Informer()
	replicaSets := factory.Apps().V1().ReplicaSets().Informer()
	pods := factory.Core().V1().Pods().Informer()
	w.deployments, w.replicaSets, w.pods = deployments.GetIndexer(), replicaSets.GetIndexer(), pods.GetIndexer()
	// A cluster installed before stateful apps existed doesn't let the agent read
	// StatefulSets until its install manifest is applied again. An informer it can't list
	// would never sync, and hold up every other status with it.
	if _, err := cs.AppsV1().StatefulSets("").List(ctx, metav1.ListOptions{LabelSelector: labelManaged + "=true", Limit: 1}); err == nil {
		w.statefulSets = factory.Apps().V1().StatefulSets().Informer().GetIndexer()
	} else {
		slog.WarnContext(ctx, "stateful apps report no status; apply the agent's install manifest again", "err", err)
	}
	factory.Start(ctx.Done())
	factory.WaitForCacheSync(ctx.Done())
	go w.pollMetrics(ctx, cs)
	go w.pollVolumes(ctx, cs)

	t := time.NewTicker(flushEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if batch := w.changes(); len(batch) > 0 {
				if err := send(batch); err == nil {
					w.markSent(batch)
				}
			}
		}
	}
}

// pollMetrics reads pod usage from metrics-server. Clusters without it keep working; apps
// just show no usage.
func (w *Watcher) pollMetrics(ctx context.Context, cs kubernetes.Interface) {
	t := time.NewTicker(metricsEvery)
	defer t.Stop()
	warned := false
	for {
		got, err := readMetrics(ctx, cs)
		if err != nil && !warned && ctx.Err() == nil {
			slog.WarnContext(ctx, "pod metrics unavailable; is metrics-server installed?", "err", err)
			warned = true
		}
		w.mu.Lock()
		w.usage = got
		w.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func readMetrics(ctx context.Context, cs kubernetes.Interface) (map[string]usage, error) {
	raw, err := cs.CoreV1().RESTClient().Get().AbsPath("/apis/metrics.k8s.io/v1beta1/pods").
		Param("labelSelector", labelManaged+"=true").DoRaw(ctx)
	if err != nil {
		return nil, err
	}
	var list struct {
		Items []struct {
			Metadata   struct{ Name, Namespace string }
			Containers []struct {
				Usage map[corev1.ResourceName]resource.Quantity
			}
		}
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	out := make(map[string]usage, len(list.Items))
	for _, item := range list.Items {
		var u usage
		for _, c := range item.Containers {
			if q, ok := c.Usage[corev1.ResourceCPU]; ok {
				u.cpuMilli += q.MilliValue()
			}
			if q, ok := c.Usage[corev1.ResourceMemory]; ok {
				u.memBytes += q.Value()
			}
		}
		out[item.Metadata.Namespace+"/"+item.Metadata.Name] = u
	}
	return out, nil
}

func NewWatcher() *Watcher { return &Watcher{sent: map[string]*agentv1.WorkloadStatus{}} }

// Reset makes the next batch a full report, for a fresh connection.
func (w *Watcher) Reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sent = map[string]*agentv1.WorkloadStatus{}
}

func (w *Watcher) markSent(batch []*agentv1.WorkloadStatus) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, s := range batch {
		w.sent[workloadKey(s.AppId, s.Slot)] = s
	}
}

func (w *Watcher) changes() []*agentv1.WorkloadStatus {
	byWorkload := map[string][]*corev1.Pod{}
	for _, item := range w.pods.List() {
		p := item.(*corev1.Pod)
		key := workloadKey(p.Labels[labelAppID], p.Labels[labelSlot])
		byWorkload[key] = append(byWorkload[key], p)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	// An app switching between stateless and stateful briefly has both a Deployment and a
	// StatefulSet. The newer one is what it runs from now on.
	latest := map[string]controller{}
	for _, item := range w.deployments.List() {
		d := item.(*appsv1.Deployment)
		w.keepNewest(latest, fromDeployment(d, w.currentHash(d)))
	}
	if w.statefulSets != nil {
		for _, item := range w.statefulSets.List() {
			w.keepNewest(latest, fromStatefulSet(item.(*appsv1.StatefulSet)))
		}
	}
	var out []*agentv1.WorkloadStatus
	for key, c := range latest {
		pods := byWorkload[key]
		s := summarize(c, pods)
		s.Instances = instances(pods, c.hashLabel, c.hash)
		if w.usage != nil {
			addUsage(s, pods, w.usage)
		}
		if w.claims != nil {
			s.Volumes = volumesOf(pods, w.claims)
		}
		if last, ok := w.sent[key]; !ok || !proto.Equal(last, s) {
			out = append(out, s)
		}
	}
	slices.SortFunc(out, func(a, b *agentv1.WorkloadStatus) int {
		return strings.Compare(workloadKey(a.AppId, a.Slot), workloadKey(b.AppId, b.Slot))
	})
	return out
}

func (w *Watcher) keepNewest(latest map[string]controller, c controller) {
	id := c.labels[labelAppID]
	if id == "" {
		return
	}
	key := workloadKey(id, c.labels[labelSlot])
	if prev, ok := latest[key]; ok && !prev.created.Before(&c.created) {
		return
	}
	latest[key] = c
}

// controller is what a status needs from a Deployment or a StatefulSet.
type controller struct {
	labels   map[string]string
	created  metav1.Time
	desired  int32
	observed bool // The controller has seen the latest spec
	ready    int32
	updated  int32
	settled  bool   // Nothing left of an older revision
	failure  string // Why the controller can't create pods, if it says so
	// hashLabel is the pod label naming the template a pod was made from; hash is the
	// current template's value of it, or empty while unknown.
	hashLabel, hash string
}

func fromDeployment(d *appsv1.Deployment, hash string) controller {
	c := controller{labels: d.Labels, created: d.CreationTimestamp, desired: 1, observed: d.Generation == d.Status.ObservedGeneration,
		ready: d.Status.ReadyReplicas, updated: d.Status.UpdatedReplicas, settled: d.Status.UnavailableReplicas == 0,
		hashLabel: appsv1.DefaultDeploymentUniqueLabelKey, hash: hash}
	if d.Spec.Replicas != nil {
		c.desired = *d.Spec.Replicas
	}
	for _, cond := range d.Status.Conditions {
		if cond.Type == appsv1.DeploymentReplicaFailure && cond.Status == corev1.ConditionTrue {
			c.failure = cond.Message
		}
	}
	return c
}

// fromStatefulSet reads a StatefulSet. Its pods carry the revision they were made from,
// and its status names the newest one.
func fromStatefulSet(s *appsv1.StatefulSet) controller {
	c := controller{labels: s.Labels, created: s.CreationTimestamp, desired: 1, observed: s.Generation == s.Status.ObservedGeneration,
		ready: s.Status.ReadyReplicas, updated: s.Status.UpdatedReplicas,
		settled:   s.Status.UpdateRevision == "" || s.Status.CurrentRevision == s.Status.UpdateRevision,
		hashLabel: appsv1.ControllerRevisionHashLabelKey, hash: s.Status.UpdateRevision}
	if s.Spec.Replicas != nil {
		c.desired = *s.Spec.Replicas
	}
	return c
}

// workloadKey identifies one Deployment of an app: the app, and its slot if it has one.
func workloadKey(appID, slot string) string {
	if slot == "" {
		return appID
	}
	return appID + "/" + slot
}

// currentHash is the pod-template-hash of the Deployment's newest ReplicaSet, which pods
// on the latest revision carry. It's empty until that ReplicaSet exists.
func (w *Watcher) currentHash(d *appsv1.Deployment) string {
	rev := d.Annotations[annotationRevision]
	if rev == "" {
		return ""
	}
	for _, item := range w.replicaSets.List() {
		rs := item.(*appsv1.ReplicaSet)
		if rs.Namespace == d.Namespace && rs.Annotations[annotationRevision] == rev && metav1.IsControlledBy(rs, d) {
			return rs.Labels[appsv1.DefaultDeploymentUniqueLabelKey]
		}
	}
	return ""
}

// Instances describes each pod of a Deployment, sorted by name so that unchanged pods
// don't look like a change. With no hash, no pod is marked outdated.
func Instances(pods []*corev1.Pod, hash string) []*agentv1.Instance {
	return instances(pods, appsv1.DefaultDeploymentUniqueLabelKey, hash)
}

func instances(pods []*corev1.Pod, hashLabel, hash string) []*agentv1.Instance {
	out := make([]*agentv1.Instance, 0, len(pods))
	for _, p := range pods {
		in := &agentv1.Instance{Name: p.Name, State: "starting",
			Outdated: hash != "" && p.Labels[hashLabel] != hash}
		for _, c := range p.Status.ContainerStatuses {
			in.Restarts += c.RestartCount
			if c.State.Waiting != nil && degraded[c.State.Waiting.Reason] {
				in.Reason, in.Message = c.State.Waiting.Reason, c.State.Waiting.Message
			}
			if t := c.LastTerminationState.Terminated; t != nil && t.Reason == "OOMKilled" && in.Reason == "CrashLoopBackOff" {
				in.Reason, in.Message = t.Reason, t.Message
			}
		}
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason == "Unschedulable" {
				in.Reason, in.Message = c.Reason, c.Message
			}
			if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
				in.State = "ready"
			}
		}
		switch {
		case p.DeletionTimestamp != nil:
			in.State = "terminating"
		case p.Status.Phase == corev1.PodFailed:
			in.State = "failed"
			if in.Reason == "" {
				in.Reason, in.Message = p.Status.Reason, p.Status.Message
			}
		case in.Reason != "" && in.State != "ready":
			in.State = "failed"
		}
		in.Message = truncate(in.Message, 500)
		out = append(out, in)
	}
	slices.SortFunc(out, func(a, b *agentv1.Instance) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// addUsage sums usage and requests over running pods. Memory is rounded to MiB so that
// small drift doesn't send an update every scrape.
func addUsage(s *agentv1.WorkloadStatus, pods []*corev1.Pod, byPod map[string]usage) {
	var cpu, mem int64
	for _, p := range pods {
		if p.Status.Phase != corev1.PodRunning || p.DeletionTimestamp != nil {
			continue
		}
		u, ok := byPod[p.Namespace+"/"+p.Name]
		if !ok {
			continue
		}
		cpu += u.cpuMilli
		mem += u.memBytes
		for _, c := range p.Spec.Containers {
			if q, ok := c.Resources.Requests[corev1.ResourceCPU]; ok {
				s.CpuRequestMillicores += q.MilliValue()
			}
			if q, ok := c.Resources.Limits[corev1.ResourceMemory]; ok {
				s.MemoryLimitBytes += q.Value()
			}
		}
	}
	const mib = 1 << 20
	mem = (mem + mib/2) / mib * mib
	s.CpuMillicores, s.MemoryBytes = &cpu, &mem
}

var degraded = map[string]bool{
	"ImagePullBackOff": true, "ErrImagePull": true, "InvalidImageName": true, "CrashLoopBackOff": true,
	"CreateContainerConfigError": true, "CreateContainerError": true, "OOMKilled": true,
	"FailedCreate": true, "Unschedulable": true,
}

// Summarize reduces a Deployment and its pods to one status. Only pods on the current
// template explain a problem: after a deploy or restart, the old pods that were failing
// are on their way out, and their errors would hide whether the new ones work. hash is the
// current pod-template-hash; with none, every pod counts.
func Summarize(d *appsv1.Deployment, pods []*corev1.Pod, hash string) *agentv1.WorkloadStatus {
	return summarize(fromDeployment(d, hash), pods)
}

// SummarizeStatefulSet is Summarize for a stateful app.
func SummarizeStatefulSet(st *appsv1.StatefulSet, pods []*corev1.Pod) *agentv1.WorkloadStatus {
	return summarize(fromStatefulSet(st), pods)
}

func summarize(c controller, pods []*corev1.Pod) *agentv1.WorkloadStatus {
	s := &agentv1.WorkloadStatus{
		AppId: c.labels[labelAppID], Slot: c.labels[labelSlot], Revision: revisionOf(c.labels), Ready: c.ready, Updated: c.updated, Desired: c.desired,
	}
	if c.failure != "" {
		s.Reason, s.Message = "FailedCreate", c.failure
	}
	// Until the controller sees a new spec, its current template is still the old one.
	observed := c.observed
	hash := c.hash
	for _, p := range pods {
		current := observed && p.DeletionTimestamp == nil && (hash == "" || p.Labels[c.hashLabel] == hash)
		for _, c := range p.Status.ContainerStatuses {
			s.Restarts += c.RestartCount
		}
		if !current {
			continue
		}
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason == "Unschedulable" {
				s.Reason, s.Message = "Unschedulable", c.Message
			}
		}
		for _, c := range p.Status.ContainerStatuses {
			if c.State.Waiting != nil && degraded[c.State.Waiting.Reason] {
				s.Reason, s.Message = c.State.Waiting.Reason, c.State.Waiting.Message
			}
			if t := c.LastTerminationState.Terminated; t != nil && t.Reason == "OOMKilled" && s.Reason == "CrashLoopBackOff" {
				s.Reason, s.Message = t.Reason, t.Message
			}
		}
	}
	switch {
	case observed && s.Ready >= s.Desired && s.Updated >= s.Desired && c.settled:
		s.Phase, s.Reason, s.Message = "healthy", "", ""
	case degraded[s.Reason]:
		s.Phase = "degraded"
	default:
		s.Phase = "progressing"
	}
	return s
}

func revisionOf(labels map[string]string) int32 {
	n, err := strconv.ParseInt(labels[labelRevision], 10, 32)
	if err != nil {
		return 0
	}
	return int32(n)
}
