package metrics

import (
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	karkivev1alpha1 "github.com/mahdidarabi/KArkive/api/v1alpha1"
	"github.com/mahdidarabi/KArkive/internal/ptr"
	"github.com/mahdidarabi/KArkive/internal/resources"
)

func TestCollector_BackupAndLastJob(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := karkivev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	success := metav1.NewTime(time.Unix(1_700_000_000, 0))
	start := metav1.NewTime(success.Add(-2 * time.Minute))
	backup := &karkivev1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{Name: "app-postgres", Namespace: "backup"},
		Spec: karkivev1alpha1.BackupSpec{
			Engine:  karkivev1alpha1.EnginePostgres,
			Suspend: ptr.To(true),
		},
		Status: karkivev1alpha1.BackupStatus{
			Phase:              karkivev1alpha1.BackupPhaseReady,
			LastSuccessfulTime: &success,
			LastScheduleTime:   &success,
		},
	}
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "karkive-app-postgres-1",
			Namespace: "backup",
			Labels: map[string]string{
				resources.LabelAppManagedBy: resources.ManagedBy,
				resources.LabelKind:         resources.KindBackup,
				resources.LabelBackupName:   "app-postgres",
			},
		},
		Status: batchv1.JobStatus{
			Succeeded:      1,
			StartTime:      &start,
			CompletionTime: &success,
		},
	}

	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(backup, job).Build()
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(&Collector{Client: c})
	fams, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}

	got := map[string]float64{}
	for _, fam := range fams {
		for _, m := range fam.Metric {
			if match(m, "backup", "app-postgres") {
				got[fam.GetName()] = m.GetGauge().GetValue()
			}
		}
	}
	if got["karkive_backup_ready"] != 1 {
		t.Errorf("ready=%v", got["karkive_backup_ready"])
	}
	if got["karkive_backup_suspended"] != 1 {
		t.Errorf("suspended=%v", got["karkive_backup_suspended"])
	}
	if got["karkive_backup_last_successful_timestamp_seconds"] != float64(success.Unix()) {
		t.Errorf("last success=%v", got["karkive_backup_last_successful_timestamp_seconds"])
	}
	if got["karkive_backup_last_job_failed"] != 0 {
		t.Errorf("last job failed=%v", got["karkive_backup_last_job_failed"])
	}
	if got["karkive_backup_last_job_duration_seconds"] != 120 {
		t.Errorf("duration=%v", got["karkive_backup_last_job_duration_seconds"])
	}
	if got["karkive_backup_last_job_info"] != 1 {
		t.Errorf("info=%v", got["karkive_backup_last_job_info"])
	}
	var outcome, reason, jobName string
	for _, fam := range fams {
		if fam.GetName() != "karkive_backup_last_job_info" {
			continue
		}
		for _, m := range fam.Metric {
			if !match(m, "backup", "app-postgres") {
				continue
			}
			for _, l := range m.Label {
				switch l.GetName() {
				case "outcome":
					outcome = l.GetValue()
				case "reason":
					reason = l.GetValue()
				case "job_name":
					jobName = l.GetValue()
				}
			}
		}
	}
	if outcome != karkivev1alpha1.LastJobOutcomeSucceeded {
		t.Errorf("outcome=%q", outcome)
	}
	if jobName != "karkive-app-postgres-1" {
		t.Errorf("job_name=%q", jobName)
	}
	if reason == "" {
		t.Error("expected reason label")
	}
}

func TestCollector_AlwaysEmitsDuration(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := karkivev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	backup := &karkivev1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{Name: "app-postgres", Namespace: "backup"},
		Spec:       karkivev1alpha1.BackupSpec{Engine: karkivev1alpha1.EnginePostgres},
		Status:     karkivev1alpha1.BackupStatus{Phase: karkivev1alpha1.BackupPhaseReady},
	}
	restore := &karkivev1alpha1.Restore{
		ObjectMeta: metav1.ObjectMeta{Name: "app-postgres", Namespace: "backup"},
		Spec:       karkivev1alpha1.RestoreSpec{Engine: karkivev1alpha1.EnginePostgres},
		Status:     karkivev1alpha1.RestoreStatus{Phase: karkivev1alpha1.RestorePhaseReady},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(backup, restore).Build()
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(&Collector{Client: c})
	fams, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, fam := range fams {
		for _, m := range fam.Metric {
			if match(m, "backup", "app-postgres") {
				got[fam.GetName()] = m.GetGauge().GetValue()
			}
		}
	}
	if _, ok := got["karkive_backup_last_job_duration_seconds"]; !ok {
		t.Fatal("expected backup duration series with no Job")
	}
	if got["karkive_backup_last_job_duration_seconds"] != 0 {
		t.Errorf("backup duration=%v", got["karkive_backup_last_job_duration_seconds"])
	}
	if _, ok := got["karkive_restore_last_job_duration_seconds"]; !ok {
		t.Fatal("expected restore duration series with no Job")
	}
	if got["karkive_restore_last_job_duration_seconds"] != 0 {
		t.Errorf("restore duration=%v", got["karkive_restore_last_job_duration_seconds"])
	}
}

func TestCollector_FailedJobWithoutCompletionTime(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := karkivev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	start := metav1.NewTime(time.Unix(1_700_000_000, 0))
	failedAt := metav1.NewTime(start.Add(30 * time.Second))
	restore := &karkivev1alpha1.Restore{
		ObjectMeta: metav1.ObjectMeta{Name: "cache-redis", Namespace: "backup"},
		Spec:       karkivev1alpha1.RestoreSpec{Engine: karkivev1alpha1.EngineRedis},
	}
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "karkive-cache-redis-1",
			Namespace: "backup",
			Labels: map[string]string{
				resources.LabelAppManagedBy: resources.ManagedBy,
				resources.LabelKind:         resources.KindRestore,
				resources.LabelRestoreName:  "cache-redis",
			},
		},
		Status: batchv1.JobStatus{
			Failed:    1,
			StartTime: &start,
			Conditions: []batchv1.JobCondition{{
				Type:               batchv1.JobFailed,
				Status:             corev1.ConditionTrue,
				LastTransitionTime: failedAt,
			}},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(restore, job).Build()
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(&Collector{Client: c})
	fams, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, fam := range fams {
		for _, m := range fam.Metric {
			if match(m, "backup", "cache-redis") {
				got[fam.GetName()] = m.GetGauge().GetValue()
			}
		}
	}
	if got["karkive_restore_last_job_failed"] != 1 {
		t.Errorf("failed=%v", got["karkive_restore_last_job_failed"])
	}
	if got["karkive_restore_last_job_duration_seconds"] != 30 {
		t.Errorf("duration=%v", got["karkive_restore_last_job_duration_seconds"])
	}
	if got["karkive_restore_last_job_info"] != 1 {
		t.Errorf("info=%v", got["karkive_restore_last_job_info"])
	}
}

func TestCollector_UsesStatusLastJobWhenJobGone(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := karkivev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	start := metav1.NewTime(time.Unix(1_700_000_000, 0))
	end := metav1.NewTime(start.Add(time.Minute))
	backup := &karkivev1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{Name: "app-postgres", Namespace: "backup"},
		Spec:       karkivev1alpha1.BackupSpec{Engine: karkivev1alpha1.EnginePostgres},
		Status: karkivev1alpha1.BackupStatus{
			LastJob: &karkivev1alpha1.LastJobStatus{
				Name:           "karkive-app-postgres-9",
				Outcome:        karkivev1alpha1.LastJobOutcomeFailed,
				Reason:         "BackoffLimitExceeded",
				StartTime:      &start,
				CompletionTime: &end,
			},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(backup).Build()
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(&Collector{Client: c})
	fams, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	var reason string
	for _, fam := range fams {
		for _, m := range fam.Metric {
			if !match(m, "backup", "app-postgres") {
				continue
			}
			got[fam.GetName()] = m.GetGauge().GetValue()
			if fam.GetName() == "karkive_backup_last_job_info" {
				for _, l := range m.Label {
					if l.GetName() == "reason" {
						reason = l.GetValue()
					}
				}
			}
		}
	}
	if got["karkive_backup_last_job_failed"] != 1 {
		t.Errorf("failed=%v", got["karkive_backup_last_job_failed"])
	}
	if got["karkive_backup_last_job_duration_seconds"] != 60 {
		t.Errorf("duration=%v", got["karkive_backup_last_job_duration_seconds"])
	}
	if reason != "BackoffLimitExceeded" {
		t.Errorf("reason=%q", reason)
	}
}

func match(m *dto.Metric, namespace, name string) bool {
	var ns, n string
	for _, l := range m.Label {
		switch l.GetName() {
		case "namespace":
			ns = l.GetValue()
		case "name":
			n = l.GetValue()
		}
	}
	return ns == namespace && n == name
}

func TestCollector_NoSeriesWithoutCRs(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := karkivev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(&Collector{Client: c})
	fams, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, fam := range fams {
		if strings.HasPrefix(fam.GetName(), "karkive_") && len(fam.Metric) > 0 {
			t.Fatalf("unexpected %s series", fam.GetName())
		}
	}
}

func TestCollector_LastObjectSize(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := karkivev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	done := metav1.NewTime(time.Unix(1_800_000_000, 0))
	withObject := &karkivev1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{Name: "app-postgres", Namespace: "backup"},
		Spec:       karkivev1alpha1.BackupSpec{Engine: karkivev1alpha1.EnginePostgres},
		Status: karkivev1alpha1.BackupStatus{LastObject: &karkivev1alpha1.LastObjectStatus{
			Key: "app/pgdump/pg_dump-app-1.dump.gpg", SizeBytes: 1677721, JobName: "job-1", CompletionTime: &done,
		}},
	}
	without := &karkivev1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{Name: "fresh", Namespace: "backup"},
		Spec:       karkivev1alpha1.BackupSpec{Engine: karkivev1alpha1.EngineRedis},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(withObject, without).Build()
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(&Collector{Client: c})
	fams, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]float64{}
	for _, fam := range fams {
		for _, m := range fam.Metric {
			for _, name := range []string{"app-postgres", "fresh"} {
				if match(m, "backup", name) {
					if got[name] == nil {
						got[name] = map[string]float64{}
					}
					got[name][fam.GetName()] = m.GetGauge().GetValue()
				}
			}
		}
	}
	if v := got["app-postgres"]["karkive_backup_last_size_bytes"]; v != 1677721 {
		t.Errorf("last_size_bytes=%v", v)
	}
	if v := got["app-postgres"]["karkive_backup_last_object_timestamp_seconds"]; v != float64(done.Unix()) {
		t.Errorf("last_object_timestamp=%v", v)
	}
	for _, metric := range []string{"karkive_backup_last_size_bytes", "karkive_backup_last_object_timestamp_seconds"} {
		if _, ok := got["fresh"][metric]; ok {
			t.Errorf("%s must be absent until an object is recorded", metric)
		}
	}
}
