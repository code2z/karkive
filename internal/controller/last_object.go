package controller

import (
	"bufio"
	"context"
	"strconv"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	karkivev1alpha1 "github.com/mahdidarabi/KArkive/api/v1alpha1"
)

// streamContainerName is the single container of a Stream Job; its termination message reports the stored object.
const streamContainerName = "stream"

// lastObjectStatus returns status.lastObject for a Stream Backup. It reads the termination message of the pod that succeeded in the last finished Job, and only when that Job succeeded and is not the one prev already describes. In every other case (failed Job, pod already deleted, a runner that does not report) it keeps prev.
// The pod is read through reader, an uncached client, so the operator does not keep an informer on every pod in the cluster for one lookup per run.
func lastObjectStatus(ctx context.Context, reader client.Reader, namespace string, prev *karkivev1alpha1.LastObjectStatus, job *karkivev1alpha1.LastJobStatus) *karkivev1alpha1.LastObjectStatus {
	if job == nil || job.Outcome != karkivev1alpha1.LastJobOutcomeSucceeded || job.Name == "" {
		return prev
	}
	if prev != nil && prev.JobName == job.Name {
		return prev
	}
	pods := &corev1.PodList{}
	if err := reader.List(ctx, pods, client.InNamespace(namespace), client.MatchingLabels{batchv1.JobNameLabel: job.Name}); err != nil {
		log.FromContext(ctx).Info("cannot list pods of the last Job; keeping status.lastObject", "job", job.Name, "error", err.Error())
		return prev
	}
	for i := range pods.Items {
		for _, cs := range pods.Items[i].Status.ContainerStatuses {
			term := cs.State.Terminated
			if cs.Name != streamContainerName || term == nil || term.ExitCode != 0 {
				continue
			}
			key, size, duration, ok := parseObjectReport(term.Message)
			if !ok {
				continue
			}
			return &karkivev1alpha1.LastObjectStatus{
				Key:             key,
				SizeBytes:       size,
				DurationSeconds: duration,
				JobName:         job.Name,
				CompletionTime:  job.CompletionTime,
			}
		}
	}
	return prev
}

// parseObjectReport reads the key=value lines report_object (scripts/stream/common.sh) writes: object, size and duration. Unknown keys are ignored; object and a positive size are required.
func parseObjectReport(msg string) (key string, size, duration int64, ok bool) {
	sc := bufio.NewScanner(strings.NewReader(msg))
	for sc.Scan() {
		k, v, found := strings.Cut(strings.TrimSpace(sc.Text()), "=")
		if !found {
			continue
		}
		switch k {
		case "object":
			key = v
		case "size":
			size, _ = strconv.ParseInt(v, 10, 64)
		case "duration":
			duration, _ = strconv.ParseInt(v, 10, 64)
		}
	}
	if duration < 0 {
		duration = 0
	}
	return key, size, duration, key != "" && size > 0
}
