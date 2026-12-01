package v1alpha1

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestValidateBackupSpec(t *testing.T) {
	ok := BackupSpec{
		Schedule:  "0 2 * * *",
		Database:  DatabaseSpec{Host: "postgres.example.svc.cluster.local", Name: "app"},
		S3:        S3Spec{Path: "app/pgdump"},
		SecretRef: corev1.LocalObjectReference{Name: "backup-creds"},
	}
	if err := ValidateBackupSpec(ok); err != nil {
		t.Fatal(err)
	}
	bad := ok
	bad.Schedule = "not a cron"
	if err := ValidateBackupSpec(bad); err == nil {
		t.Fatal("expected invalid schedule")
	}
	missing := ok
	missing.SecretRef.Name = ""
	if err := ValidateBackupSpec(missing); err == nil {
		t.Fatal("expected missing secretRef")
	}

	local := ok
	local.S3 = S3Spec{Enabled: boolPtr(false)}
	if err := ValidateBackupSpec(local); err != nil {
		t.Fatal(err)
	}
	local.Persistence = &PersistenceSpec{Enabled: boolPtr(false)}
	if err := ValidateBackupSpec(local); err == nil {
		t.Fatal("expected persistence when S3 is disabled")
	}
	noPath := ok
	noPath.S3.Path = ""
	if err := ValidateBackupSpec(noPath); err == nil {
		t.Fatal("expected s3.path when S3 is enabled")
	}

	holder := ok
	holder.Runtime = &RuntimeSpec{Mode: RuntimeModeCronJobWithVolumeHolder}
	if err := ValidateBackupSpec(holder); err != nil {
		t.Fatal(err)
	}
	holder.Persistence = &PersistenceSpec{Enabled: boolPtr(false)}
	if err := ValidateBackupSpec(holder); err == nil {
		t.Fatal("expected persistence for CronJobWithVolumeHolder")
	}
	unimpl := ok
	unimpl.Runtime = &RuntimeSpec{Mode: RuntimeModePersistentPodWithTriggerJob}
	if err := ValidateBackupSpec(unimpl); err == nil {
		t.Fatal("expected reject for PersistentPodWithTriggerJob")
	}
	unimpl.Runtime.Mode = RuntimeModePersistentPodWithInPodCron
	if err := ValidateBackupSpec(unimpl); err == nil {
		t.Fatal("expected reject for PersistentPodWithInPodCron")
	}
}

func TestValidateBackupSpec_PVC(t *testing.T) {
	ok := BackupSpec{
		Engine:    EnginePVC,
		Schedule:  "0 3 * * *",
		PVC:       &PVCSourceSpec{ClaimName: "nextcloud-data", Path: "data/", Excludes: []string{"cache", "./tmp"}},
		S3:        S3Spec{Path: "nextcloud/pvcdump"},
		SecretRef: corev1.LocalObjectReference{Name: "backup-creds"},
	}
	if err := ValidateBackupSpec(ok); err != nil {
		t.Fatalf("pvc backup without database should be valid: %v", err)
	}

	for name, mutate := range map[string]func(*BackupSpec){
		"missing pvc":       func(s *BackupSpec) { s.PVC = nil },
		"missing claimName": func(s *BackupSpec) { s.PVC = &PVCSourceSpec{} },
		"absolute path":     func(s *BackupSpec) { s.PVC.Path = "/data" },
		"parent path":       func(s *BackupSpec) { s.PVC.Path = "data/../../etc" },
		"dotdot path":       func(s *BackupSpec) { s.PVC.Path = ".." },
		"empty exclude":     func(s *BackupSpec) { s.PVC.Excludes = []string{" "} },
		"multiline exclude": func(s *BackupSpec) { s.PVC.Excludes = []string{"a\nb"} },
		"empty selector":    func(s *BackupSpec) { s.PVC.ConsumerSelector = &metav1.LabelSelector{} },
		"bad selector": func(s *BackupSpec) {
			s.PVC.ConsumerSelector = &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "app", Operator: "Nope"}}}
		},
	} {
		spec := ok
		spec.PVC = ok.PVC.DeepCopy()
		mutate(&spec)
		if err := ValidateBackupSpec(spec); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}

	withSelector := ok
	withSelector.PVC = ok.PVC.DeepCopy()
	withSelector.PVC.ConsumerSelector = &metav1.LabelSelector{MatchLabels: map[string]string{"app": "nextcloud"}}
	if err := ValidateBackupSpec(withSelector); err != nil {
		t.Fatal(err)
	}
	nestedDots := ok
	nestedDots.PVC = &PVCSourceSpec{ClaimName: "c", Path: "a/../b"}
	if err := ValidateBackupSpec(nestedDots); err == nil {
		t.Fatal("expected any .. segment to be rejected")
	}
	dotted := ok
	dotted.PVC = &PVCSourceSpec{ClaimName: "c", Path: "./a..b/c"}
	if err := ValidateBackupSpec(dotted); err != nil {
		t.Fatalf("./a..b/c has no .. segment: %v", err)
	}

	db := BackupSpec{
		Schedule:  "0 2 * * *",
		Database:  DatabaseSpec{Host: "postgres", Name: "app"},
		PVC:       &PVCSourceSpec{ClaimName: "data"},
		S3:        S3Spec{Path: "app/pgdump"},
		SecretRef: corev1.LocalObjectReference{Name: "backup-creds"},
	}
	if err := ValidateBackupSpec(db); err == nil {
		t.Fatal("expected spec.pvc to be rejected for database engines")
	}
	db.PVC = nil
	db.Database = DatabaseSpec{}
	if err := ValidateBackupSpec(db); err == nil {
		t.Fatal("database engines still require spec.database")
	}
}

func TestValidateRestoreSpec(t *testing.T) {
	ok := RestoreSpec{
		Engine:         EnginePostgres,
		Schedule:       "30 2 * * *",
		Database:       DatabaseSpec{Host: "postgres.example.svc.cluster.local", Name: "app"},
		S3:             S3Spec{Path: "app/pgdump"},
		SecretRef:      corev1.LocalObjectReference{Name: "restore-creds"},
		PostgresSecret: &SecretKeySelector{Name: "postgres"},
	}
	if err := ValidateRestoreSpec(ok); err != nil {
		t.Fatal(err)
	}
	redis := ok
	redis.Engine = EngineRedis
	redis.PostgresSecret = nil
	if err := ValidateRestoreSpec(redis); err == nil {
		t.Fatal("expected redisSecret")
	}
	redis.RedisSecret = &SecretKeySelector{Name: "redis"}
	if err := ValidateRestoreSpec(redis); err != nil {
		t.Fatal(err)
	}
	disabled := ok
	disabled.S3.Enabled = boolPtr(false)
	if err := ValidateRestoreSpec(disabled); err == nil {
		t.Fatal("expected reject when restore s3.enabled is false")
	}
	lite := ok
	lite.Persistence = &PersistenceSpec{Enabled: boolPtr(false)}
	lite.Runtime = &RuntimeSpec{Mode: RuntimeModeCronJobWithVolumeHolder}
	if err := ValidateRestoreSpec(lite); err == nil {
		t.Fatal("expected reject VolumeHolder without persistence")
	}
	pvc := ok
	pvc.Engine = EnginePVC
	if err := ValidateRestoreSpec(pvc); err == nil {
		t.Fatal("expected reject for engine pvc restore")
	}
}

func TestValidateRestoreSpec_RedisRestoreMethod(t *testing.T) {
	redis := RestoreSpec{
		Engine:      EngineRedis,
		Schedule:    "30 2 * * *",
		Database:    DatabaseSpec{Host: "redis.example.svc.cluster.local", Name: "cache"},
		S3:          S3Spec{Path: "cache/redisdump"},
		SecretRef:   corev1.LocalObjectReference{Name: "restore-creds"},
		RedisSecret: &SecretKeySelector{Name: "redis"},
	}
	if got := redis.EffectiveRedisRestoreMethod(); got != RedisRestorePullInTarget {
		t.Fatalf("default method=%s, want PullInTarget", got)
	}
	for _, m := range []RedisRestoreMethod{RedisRestorePullInTarget, RedisRestorePushToTarget} {
		s := redis
		s.RedisRestoreMethod = m
		if err := ValidateRestoreSpec(s); err != nil {
			t.Errorf("%s: %v", m, err)
		}
	}
	bad := redis
	bad.RedisRestoreMethod = "Replicaof"
	if err := ValidateRestoreSpec(bad); err == nil {
		t.Error("expected reject for an unknown method")
	}
	stage := redis
	stage.RedisRestoreMethod = RedisRestorePushToTarget
	stage.Pipeline = &PipelineSpec{Mode: PipelineModeStage}
	if err := ValidateRestoreSpec(stage); err == nil {
		t.Error("expected reject for PushToTarget in Stage mode")
	}
	stage.RedisRestoreMethod = RedisRestorePullInTarget
	if err := ValidateRestoreSpec(stage); err != nil {
		t.Errorf("PullInTarget in Stage mode: %v", err)
	}
	pg := RestoreSpec{
		Engine:             EnginePostgres,
		Schedule:           "30 2 * * *",
		Database:           DatabaseSpec{Host: "postgres.example.svc.cluster.local", Name: "app"},
		S3:                 S3Spec{Path: "app/pgdump"},
		SecretRef:          corev1.LocalObjectReference{Name: "restore-creds"},
		PostgresSecret:     &SecretKeySelector{Name: "postgres"},
		RedisRestoreMethod: RedisRestorePushToTarget,
	}
	if err := ValidateRestoreSpec(pg); err == nil {
		t.Error("expected reject for redisRestoreMethod on engine postgres")
	}
}

func boolPtr(v bool) *bool { return &v }

func TestValidatePipeline(t *testing.T) {
	stream := &PipelineSpec{Mode: PipelineModeStream}
	b := BackupSpec{Schedule: "0 2 * * *", Database: DatabaseSpec{Host: "h", Name: "d"}, S3: S3Spec{Path: "p"}, SecretRef: corev1.LocalObjectReference{Name: "s"}, Pipeline: stream}
	if err := ValidateBackupSpec(b); err != nil {
		t.Fatalf("stream backup: %v", err)
	}
	b.Pipeline = &PipelineSpec{Mode: PipelineModeStream, Jobs: ptrInt32(0)}
	if err := ValidateBackupSpec(b); err == nil {
		t.Fatal("jobs 0 must be rejected")
	}
	b.Pipeline = &PipelineSpec{CompressionLevel: ptrInt32(22)}
	if err := ValidateBackupSpec(b); err == nil {
		t.Fatal("compressionLevel 22 must be rejected")
	}
	r := RestoreSpec{Engine: EngineRedis, Schedule: "0 2 * * *", Database: DatabaseSpec{Host: "h", Name: "d"}, S3: S3Spec{Path: "p"}, SecretRef: corev1.LocalObjectReference{Name: "s"}, RedisSecret: &SecretKeySelector{Name: "r"}, Pipeline: stream}
	if err := ValidateRestoreSpec(r); err != nil {
		t.Fatalf("stream redis restore: %v", err)
	}
}

func ptrInt32(v int32) *int32 { return &v }

func TestValidateEncryption(t *testing.T) {
	b := BackupSpec{Schedule: "0 2 * * *", Database: DatabaseSpec{Host: "h", Name: "d"}, S3: S3Spec{Path: "p"}, SecretRef: corev1.LocalObjectReference{Name: "s"}}
	r := RestoreSpec{Schedule: "0 2 * * *", Database: DatabaseSpec{Host: "h", Name: "d"}, S3: S3Spec{Path: "p"}, SecretRef: corev1.LocalObjectReference{Name: "s"}, PostgresSecret: &SecretKeySelector{Name: "pg"}}
	for _, enc := range []*EncryptionSpec{nil, {}, {Method: EncryptionMethodGPG}, {Method: EncryptionMethodAge}} {
		b.Encryption, r.Encryption = enc, enc
		if err := ValidateBackupSpec(b); err != nil {
			t.Errorf("backup encryption %v: %v", enc, err)
		}
		if err := ValidateRestoreSpec(r); err != nil {
			t.Errorf("restore encryption %v: %v", enc, err)
		}
	}
	for _, m := range []EncryptionMethod{"pgp", "AGE", "none"} {
		b.Encryption = &EncryptionSpec{Method: m}
		r.Encryption = &EncryptionSpec{Method: m}
		if err := ValidateBackupSpec(b); err == nil || !strings.Contains(err.Error(), "spec.encryption.method") {
			t.Errorf("backup method %q: err=%v", m, err)
		}
		if err := ValidateRestoreSpec(r); err == nil || !strings.Contains(err.Error(), "spec.encryption.method") {
			t.Errorf("restore method %q: err=%v", m, err)
		}
	}
	// age with engine pvc backup and Stream mode.
	pvc := BackupSpec{Engine: EnginePVC, Schedule: "0 2 * * *", PVC: &PVCSourceSpec{ClaimName: "data"}, S3: S3Spec{Path: "p"}, SecretRef: corev1.LocalObjectReference{Name: "s"},
		Encryption: &EncryptionSpec{Method: EncryptionMethodAge}, Pipeline: &PipelineSpec{Mode: PipelineModeStream}}
	if err := ValidateBackupSpec(pvc); err != nil {
		t.Errorf("pvc age stream: %v", err)
	}
}

func TestValidateJobRestartPolicy(t *testing.T) {
	b := BackupSpec{Schedule: "0 2 * * *", Database: DatabaseSpec{Host: "h", Name: "d"}, S3: S3Spec{Path: "p"}, SecretRef: corev1.LocalObjectReference{Name: "s"}}
	r := RestoreSpec{Schedule: "0 2 * * *", Database: DatabaseSpec{Host: "h", Name: "d"}, S3: S3Spec{Path: "p"}, SecretRef: corev1.LocalObjectReference{Name: "s"}, PostgresSecret: &SecretKeySelector{Name: "pg"}}
	if err := validateJobPolicy(nil); err != nil {
		t.Errorf("nil job: %v", err)
	}
	for _, p := range []corev1.RestartPolicy{"", corev1.RestartPolicyNever, corev1.RestartPolicyOnFailure} {
		if err := validateJobPolicy(&JobPolicy{RestartPolicy: p}); err != nil {
			t.Errorf("restartPolicy %q: %v", p, err)
		}
		b.Job, r.Job = &JobPolicy{RestartPolicy: p}, &JobPolicy{RestartPolicy: p}
		if err := ValidateBackupSpec(b); err != nil {
			t.Errorf("backup restartPolicy %q: %v", p, err)
		}
		if err := ValidateRestoreSpec(r); err != nil {
			t.Errorf("restore restartPolicy %q: %v", p, err)
		}
	}
	// Jobs only allow Never and OnFailure; Always would fail at CronJob apply.
	for _, p := range []corev1.RestartPolicy{corev1.RestartPolicyAlways, "never", "Sometimes"} {
		if err := validateJobPolicy(&JobPolicy{RestartPolicy: p}); err == nil || !strings.Contains(err.Error(), "spec.job.restartPolicy") {
			t.Errorf("restartPolicy %q: err=%v", p, err)
		}
		b.Job, r.Job = &JobPolicy{RestartPolicy: p}, &JobPolicy{RestartPolicy: p}
		if err := ValidateBackupSpec(b); err == nil || !strings.Contains(err.Error(), "spec.job.restartPolicy") {
			t.Errorf("backup restartPolicy %q: err=%v", p, err)
		}
		if err := ValidateRestoreSpec(r); err == nil || !strings.Contains(err.Error(), "spec.job.restartPolicy") {
			t.Errorf("restore restartPolicy %q: err=%v", p, err)
		}
	}
}

func TestValidateRestoreIdentifiers(t *testing.T) {
	restore := func(engine Engine, name, owner string) RestoreSpec {
		r := RestoreSpec{Engine: engine, Schedule: "0 2 * * *", Database: DatabaseSpec{Host: "h", Name: name, OwnerRole: owner}, S3: S3Spec{Path: "p"}, SecretRef: corev1.LocalObjectReference{Name: "s"},
			PostgresSecret: &SecretKeySelector{Name: "pg"}, MariaDBSecret: &SecretKeySelector{Name: "my"}, RedisSecret: &SecretKeySelector{Name: "r"}}
		return r
	}
	bad := []string{`app"db`, "app'db", "app db", "a=b", "app.db", "données", "app\ndb", "x`y"}

	for _, engine := range []Engine{"", EnginePostgres, EngineMariaDB} {
		for _, name := range []string{"app_db", "my-app", "App01"} {
			if err := ValidateRestoreSpec(restore(engine, name, "")); err != nil {
				t.Errorf("%q name %q: %v", engine, name, err)
			}
		}
		for _, name := range bad {
			err := ValidateRestoreSpec(restore(engine, name, ""))
			if err == nil || !strings.Contains(err.Error(), "spec.database.name must match [A-Za-z0-9_-]+") {
				t.Errorf("%q name %q: err=%v", engine, name, err)
			}
		}
	}
	for _, engine := range []Engine{"", EnginePostgres} {
		for _, owner := range []string{"", "app_db", "my-app"} {
			if err := ValidateRestoreSpec(restore(engine, "app", owner)); err != nil {
				t.Errorf("%q ownerRole %q: %v", engine, owner, err)
			}
		}
		for _, owner := range bad {
			err := ValidateRestoreSpec(restore(engine, "app", owner))
			if err == nil || !strings.Contains(err.Error(), "spec.database.ownerRole must match [A-Za-z0-9_-]+") {
				t.Errorf("%q ownerRole %q: err=%v", engine, owner, err)
			}
		}
	}
	// Redis uses the name only as a label, and only Postgres reads ownerRole: both stay unchecked there, as before.
	for _, s := range []RestoreSpec{restore(EngineRedis, "cache.v2 main", ""), restore(EngineRedis, "cache", `o"wner`), restore(EngineMariaDB, "app", `o"wner`)} {
		if err := ValidateRestoreSpec(s); err != nil {
			t.Errorf("%s name %q owner %q: %v", s.Engine, s.Database.Name, s.Database.OwnerRole, err)
		}
	}

	// Backup is unchanged: existing CRs with such names keep passing admission.
	for _, engine := range []Engine{EnginePostgres, EngineMariaDB, EngineRedis} {
		for _, name := range bad {
			b := BackupSpec{Engine: engine, Schedule: "0 2 * * *", Database: DatabaseSpec{Host: "h", Name: name, OwnerRole: name}, S3: S3Spec{Path: "p"}, SecretRef: corev1.LocalObjectReference{Name: "s"}}
			if err := ValidateBackupSpec(b); err != nil {
				t.Errorf("backup %s name %q: %v", engine, name, err)
			}
		}
	}
}

func TestPipelineModeDefaultsToStream(t *testing.T) {
	var nilSpec *PipelineSpec
	for _, p := range []*PipelineSpec{nilSpec, {}} {
		if p.EffectiveMode() != PipelineModeStream || !p.IsStream() {
			t.Errorf("%v: mode=%q, want Stream", p, p.EffectiveMode())
		}
	}
	if (&PipelineSpec{Mode: PipelineModeStage}).IsStream() {
		t.Error("explicit Stage must stay Stage")
	}
}
