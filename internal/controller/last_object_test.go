package controller

import (
	"context"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	karkivev1alpha1 "github.com/mahdidarabi/KArkive/api/v1alpha1"
	"github.com/mahdidarabi/KArkive/internal/resources"
)

func TestParseObjectReport(t *testing.T) {
	for _, tc := range []struct {
		msg      string
		key      string
		size     int64
		duration int64
		ok       bool
	}{
		{"object=app/pgdump/pg_dump-app-1.dump.gpg\nsize=1677721\nduration=4\n", "app/pgdump/pg_dump-app-1.dump.gpg", 1677721, 4, true},
		{"size=10\nobject=retained/x.age\n", "retained/x.age", 10, 0, true},
		{"object=a\nsize=0\nduration=3\n", "a", 0, 3, false},
		{"object=a\nsize=abc\n", "a", 0, 0, false},
		{"size=10\n", "", 10, 0, false},
		{"object=a\nsize=10\nduration=-5\nextra=1\n", "a", 10, 0, true},
		{"", "", 0, 0, false},
	} {
		key, size, duration, ok := parseObjectReport(tc.msg)
		if key != tc.key || size != tc.size || duration != tc.duration || ok != tc.ok {
			t.Errorf("%q: got (%q, %d, %d, %v), want (%q, %d, %d, %v)", tc.msg, key, size, duration, ok, tc.key, tc.size, tc.duration, tc.ok)
		}
	}
}

func streamBackupFixture() (*karkivev1alpha1.Backup, *corev1.Secret) {
	backup := &karkivev1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{Name: "app-postgres", Namespace: "backup"},
		Spec: karkivev1alpha1.BackupSpec{
			Engine:    karkivev1alpha1.EnginePostgres,
			Schedule:  "0 2 * * *",
			Database:  karkivev1alpha1.DatabaseSpec{Host: "postgres.example.svc.cluster.local", Name: "app"},
			S3:        karkivev1alpha1.S3Spec{Endpoint: "https://s3.example.com", Bucket: "backups", Path: "app/pgdump"},
			SecretRef: corev1.LocalObjectReference{Name: "backup-creds"},
		},
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "backup-creds", Namespace: "backup"},
		Data: map[string][]byte{
			"username": []byte("app"), "password": []byte("secret"),
			"s3_access_key": []byte("ak"), "s3_secret_key": []byte("sk"), "gpg_passphrase": []byte("pgp"),
		},
	}
	return backup, secret
}

func backupJob(name string, failed bool, finished time.Time) *batchv1.Job {
	at := metav1.NewTime(finished)
	start := metav1.NewTime(finished.Add(-time.Minute))
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "backup",
			Labels: map[string]string{
				resources.LabelAppManagedBy: resources.ManagedBy,
				resources.LabelKind:         resources.KindBackup,
				resources.LabelBackupName:   "app-postgres",
			},
		},
		Status: batchv1.JobStatus{StartTime: &start},
	}
	if failed {
		job.Status.Failed = 1
		job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded", LastTransitionTime: at}}
	} else {
		job.Status.Succeeded = 1
		job.Status.CompletionTime = &at
	}
	return job
}

func jobPod(job, name string, exitCode int32, message string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "backup", Labels: map[string]string{batchv1.JobNameLabel: job}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			Name:  streamContainerName,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: exitCode, Message: message}},
		}}},
	}
}

func reconcileBackup(t *testing.T, c client.Client) *karkivev1alpha1.Backup {
	t.Helper()
	r := &BackupReconciler{Client: c, Scheme: c.Scheme(), Recorder: record.NewFakeRecorder(16)}
	key := types.NamespacedName{Name: "app-postgres", Namespace: "backup"}
	if _, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: key}); err != nil {
		t.Fatal(err)
	}
	got := &karkivev1alpha1.Backup{}
	if err := c.Get(context.Background(), key, got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestBackupReconcile_RecordsLastObjectFromStreamPod(t *testing.T) {
	scheme := testScheme(t)
	backup, secret := streamBackupFixture()
	finished := time.Unix(1_800_000_000, 0)
	job := backupJob("karkive-backup-app-postgres-1", false, finished)
	// A retry pod that failed after reporting a partial object, then the pod that succeeded: only the successful one counts.
	failedPod := jobPod(job.Name, "karkive-backup-app-postgres-1-aaaaa", 1, "object=app/pgdump/partial.dump.gpg\nsize=5\nduration=1\n")
	okPod := jobPod(job.Name, "karkive-backup-app-postgres-1-bbbbb", 0, "object=app/pgdump/pg_dump-app-2027-01-15-08-00-00.dump.gpg\nsize=1677721\nduration=4\n")
	c := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(backup, secret, job, failedPod, okPod).
		WithStatusSubresource(&karkivev1alpha1.Backup{}).Build()

	got := reconcileBackup(t, c).Status.LastObject
	if got == nil {
		t.Fatal("expected status.lastObject")
	}
	if got.Key != "app/pgdump/pg_dump-app-2027-01-15-08-00-00.dump.gpg" || got.SizeBytes != 1677721 || got.DurationSeconds != 4 || got.JobName != job.Name {
		t.Errorf("lastObject=%+v", got)
	}
	if got.CompletionTime == nil || !got.CompletionTime.Time.Equal(finished) {
		t.Errorf("completionTime=%v, want %v", got.CompletionTime, finished)
	}
}

func TestBackupReconcile_FailedJobKeepsLastObject(t *testing.T) {
	scheme := testScheme(t)
	backup, secret := streamBackupFixture()
	prev := &karkivev1alpha1.LastObjectStatus{Key: "app/pgdump/old.dump.gpg", SizeBytes: 100, JobName: "karkive-backup-app-postgres-0"}
	backup.Status.LastObject = prev
	job := backupJob("karkive-backup-app-postgres-1", true, time.Unix(1_800_000_000, 0))
	// Even a pod that reported an object must not count when the Job failed.
	pod := jobPod(job.Name, "karkive-backup-app-postgres-1-aaaaa", 0, "object=app/pgdump/new.dump.gpg\nsize=5\n")
	c := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(backup, secret, job, pod).
		WithStatusSubresource(&karkivev1alpha1.Backup{}).Build()

	got := reconcileBackup(t, c).Status.LastObject
	if got == nil || got.Key != prev.Key || got.SizeBytes != prev.SizeBytes {
		t.Errorf("lastObject=%+v, want the previous object", got)
	}
}

func TestBackupReconcile_LastObjectSurvivesPodCleanup(t *testing.T) {
	scheme := testScheme(t)
	backup, secret := streamBackupFixture()
	job := backupJob("karkive-backup-app-postgres-1", false, time.Unix(1_800_000_000, 0))
	// Recorded from an older Job; the new Job's pods are already gone (TTL or history limit), so nothing replaces it.
	prev := &karkivev1alpha1.LastObjectStatus{Key: "app/pgdump/x.dump.gpg", SizeBytes: 42, JobName: "karkive-backup-app-postgres-0"}
	backup.Status.LastObject = prev
	c := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(backup, secret, job).
		WithStatusSubresource(&karkivev1alpha1.Backup{}).Build()

	got := reconcileBackup(t, c).Status.LastObject
	if got == nil || got.Key != prev.Key || got.SizeBytes != 42 {
		t.Errorf("lastObject=%+v, want the recorded object", got)
	}
}

func TestBackupReconcile_StageModeHasNoLastObject(t *testing.T) {
	scheme := testScheme(t)
	backup, secret := streamBackupFixture()
	backup.Spec.Pipeline = &karkivev1alpha1.PipelineSpec{Mode: karkivev1alpha1.PipelineModeStage}
	job := backupJob("karkive-backup-app-postgres-1", false, time.Unix(1_800_000_000, 0))
	pod := jobPod(job.Name, "karkive-backup-app-postgres-1-aaaaa", 0, "object=a\nsize=5\n")
	c := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(backup, secret, job, pod).
		WithStatusSubresource(&karkivev1alpha1.Backup{}).Build()

	if got := reconcileBackup(t, c).Status.LastObject; got != nil {
		t.Errorf("Stage mode lastObject=%+v, want nil", got)
	}
}
