package handler

import (
	"context"
	"fmt"
	"time"

	"github.com/yunseong/insta-factorio/services/metrics"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

type podTimings struct {
	scheduledMs      int64
	containerStartMs int64
	readinessMs      int64
}

type podTimingTracker struct {
	timings            podTimings
	scheduledAt        *time.Time
	containerStartedAt *time.Time
	containersReadyAt  *time.Time
}

func (tr *podTimingTracker) onScheduled(waitStart, t time.Time) {
	if tr.scheduledAt != nil {
		return
	}
	tr.scheduledAt = &t
	d := t.Sub(waitStart)
	tr.timings.scheduledMs = d.Milliseconds()
	metrics.CreateSessionDuration.WithLabelValues("pod_scheduled").Observe(d.Seconds())
}

func (tr *podTimingTracker) onServerBound(t time.Time) {
	if tr.scheduledAt == nil || tr.containersReadyAt != nil {
		return
	}
	tr.containersReadyAt = &t
}

func (tr *podTimingTracker) onContainerStarted(t time.Time) {
	if tr.containerStartedAt != nil || tr.scheduledAt == nil {
		return
	}
	tr.containerStartedAt = &t
	d := t.Sub(*tr.scheduledAt)
	tr.timings.containerStartMs = d.Milliseconds()
	metrics.CreateSessionDuration.WithLabelValues("container_start").Observe(d.Seconds())
}

func (tr *podTimingTracker) onReadinessKnown() {
	if tr.containersReadyAt == nil || tr.containerStartedAt == nil || tr.timings.readinessMs != 0 {
		return
	}
	d := tr.containersReadyAt.Sub(*tr.containerStartedAt)
	tr.timings.readinessMs = d.Milliseconds()
	metrics.CreateSessionDuration.WithLabelValues("readiness").Observe(d.Seconds())
}

func watchPodToReady(ctx context.Context, client kubernetes.Interface, namespace, name string, waitStart time.Time, onIP func(podIP string) error) (podTimings, error) {
	watcher, err := client.CoreV1().Pods(namespace).Watch(ctx, metav1.ListOptions{
		FieldSelector: fmt.Sprintf("metadata.name=%s", name),
	})
	if err != nil {
		return podTimings{}, err
	}
	defer watcher.Stop()

	var tracker podTimingTracker
	ipNotified := false

	for {
		select {
		case <-ctx.Done():
			return tracker.timings, ctx.Err()
		case event, ok := <-watcher.ResultChan():
			if !ok {
				return tracker.timings, fmt.Errorf("watch channel closed")
			}
			pod, ok := event.Object.(*corev1.Pod)
			if !ok {
				continue
			}

			now := time.Now()

			for _, c := range pod.Status.Conditions {
				switch {
				case c.Type == corev1.PodScheduled && c.Status == corev1.ConditionTrue:
					tracker.onScheduled(waitStart, now)
				case string(c.Type) == readinessGateCondition && c.Status == corev1.ConditionTrue:
					tracker.onServerBound(now)
				}
			}

			if len(pod.Status.ContainerStatuses) > 0 {
				if s := pod.Status.ContainerStatuses[0]; s.State.Running != nil {
					tracker.onContainerStarted(now)
				}
			}

			tracker.onReadinessKnown()

			if !ipNotified && pod.Status.PodIP != "" {
				ipNotified = true
				if err := onIP(pod.Status.PodIP); err != nil {
					return tracker.timings, err
				}
			}

			if ipNotified && isPodReady(pod) {
				return tracker.timings, nil
			}
		}
	}
}

func isPodReady(pod *corev1.Pod) bool {
	for _, c := range pod.Status.Conditions {
		if string(c.Type) == readinessGateCondition && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

func observeStep(step string, since time.Time) int64 {
	d := time.Since(since)
	metrics.CreateSessionDuration.WithLabelValues(step).Observe(d.Seconds())
	return d.Milliseconds()
}
