package v1alpha1

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/robfig/cron/v3"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ValidateBackupSpec checks Backup fields the operator can evaluate without the cluster.
func ValidateBackupSpec(spec BackupSpec) error {
	if err := validateSchedule(spec.Schedule); err != nil {
		return err
	}
	if spec.Engine == EnginePVC {
		if err := validatePVCSource(spec.PVC); err != nil {
			return err
		}
	} else {
		if spec.PVC != nil {
			return fmt.Errorf("spec.pvc is only valid with engine pvc")
		}
		if spec.Database.Host == "" {
			return fmt.Errorf("spec.database.host is required")
		}
		if spec.Database.Name == "" {
			return fmt.Errorf("spec.database.name is required")
		}
	}
	if spec.S3.EnabledOrDefault() {
		if spec.S3.Path == "" {
			return fmt.Errorf("spec.s3.path is required")
		}
	} else if spec.Persistence != nil && spec.Persistence.Enabled != nil && !*spec.Persistence.Enabled {
		return fmt.Errorf("spec.persistence.enabled must be true when spec.s3.enabled is false (dumps stay in retained/ on the PVC)")
	}
	if spec.SecretRef.Name == "" {
		return fmt.Errorf("spec.secretRef.name is required")
	}
	if err := validateJobPolicy(spec.Job); err != nil {
		return err
	}
	if err := validateRuntime(spec.Runtime, spec.Persistence); err != nil {
		return err
	}
	if err := validateEncryption(spec.Encryption); err != nil {
		return err
	}
	return validatePipeline(spec.Pipeline)
}

// ValidateRestoreSpec checks Restore fields the operator can evaluate without the cluster.
func ValidateRestoreSpec(spec RestoreSpec) error {
	if err := validateSchedule(spec.Schedule); err != nil {
		return err
	}
	if spec.Engine == EnginePVC {
		return fmt.Errorf("engine pvc is backup-only; restore a PVC archive manually (gpg --decrypt | tar -x)")
	}
	if spec.Database.Host == "" {
		return fmt.Errorf("spec.database.host is required")
	}
	if spec.Database.Name == "" {
		return fmt.Errorf("spec.database.name is required")
	}
	if err := validateRestoreIdentifiers(spec); err != nil {
		return err
	}
	if !spec.S3.EnabledOrDefault() {
		return fmt.Errorf("spec.s3.enabled cannot be false; restore from local retained dumps is not implemented")
	}
	if spec.S3.Path == "" {
		return fmt.Errorf("spec.s3.path is required")
	}
	if spec.SecretRef.Name == "" {
		return fmt.Errorf("spec.secretRef.name is required")
	}
	switch engine := spec.Engine; engine {
	case EngineMariaDB:
		if spec.MariaDBSecret == nil || spec.MariaDBSecret.Name == "" {
			return fmt.Errorf("spec.mariadbSecret.name is required")
		}
	case EngineRedis:
		if spec.RedisSecret == nil || spec.RedisSecret.Name == "" {
			return fmt.Errorf("spec.redisSecret.name is required")
		}
	default:
		if spec.PostgresSecret == nil || spec.PostgresSecret.Name == "" {
			return fmt.Errorf("spec.postgresSecret.name is required")
		}
	}
	if err := validateJobPolicy(spec.Job); err != nil {
		return err
	}
	if err := validateRuntime(spec.Runtime, spec.Persistence); err != nil {
		return err
	}
	if err := validateEncryption(spec.Encryption); err != nil {
		return err
	}
	if err := validateRedisRestoreMethod(spec); err != nil {
		return err
	}
	return validatePipeline(spec.Pipeline)
}

// restoreIdentifier is the database and owner role rule of the restore scripts (stream/restore.sh, restore/pgrestore.sh, restore/mysqlrestore.sh), which put these names into SQL. Kept equal to it so the webhook is never stricter than the Job.
var restoreIdentifier = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// validateRestoreIdentifiers checks the Postgres database and owner role and the MariaDB database name. Redis only uses spec.database.name as a label, so it is not checked; ownerRole is left alone outside Postgres, where nothing reads it.
func validateRestoreIdentifiers(spec RestoreSpec) error {
	switch spec.Engine {
	case EngineRedis:
		return nil
	case EngineMariaDB:
	default:
		if r := spec.Database.OwnerRole; r != "" && !restoreIdentifier.MatchString(r) {
			return fmt.Errorf("spec.database.ownerRole must match [A-Za-z0-9_-]+")
		}
	}
	if !restoreIdentifier.MatchString(spec.Database.Name) {
		return fmt.Errorf("spec.database.name must match [A-Za-z0-9_-]+")
	}
	return nil
}

func validateRedisRestoreMethod(spec RestoreSpec) error {
	switch spec.RedisRestoreMethod {
	case "":
		return nil
	case RedisRestorePullInTarget, RedisRestorePushToTarget:
	default:
		return fmt.Errorf("spec.redisRestoreMethod %q is invalid; must be PullInTarget or PushToTarget", spec.RedisRestoreMethod)
	}
	if spec.Engine != EngineRedis {
		return fmt.Errorf("spec.redisRestoreMethod only applies to engine redis")
	}
	if spec.RedisRestoreMethod == RedisRestorePushToTarget && !spec.Pipeline.IsStream() {
		return fmt.Errorf("spec.redisRestoreMethod PushToTarget needs spec.pipeline.mode Stream")
	}
	return nil
}

func validateEncryption(e *EncryptionSpec) error {
	switch m := e.EffectiveMethod(); m {
	case EncryptionMethodGPG, EncryptionMethodAge:
		return nil
	default:
		return fmt.Errorf("spec.encryption.method %q is invalid; must be gpg or age", m)
	}
}

func validatePipeline(p *PipelineSpec) error {
	if p == nil {
		return nil
	}
	switch p.EffectiveMode() {
	case PipelineModeStage, PipelineModeStream:
	default:
		return fmt.Errorf("spec.pipeline.mode must be Stage or Stream")
	}
	if p.Jobs != nil && (*p.Jobs < 1 || *p.Jobs > 32) {
		return fmt.Errorf("spec.pipeline.jobs must be between 1 and 32")
	}
	if p.CompressionLevel != nil && (*p.CompressionLevel < 1 || *p.CompressionLevel > 19) {
		return fmt.Errorf("spec.pipeline.compressionLevel must be between 1 and 19")
	}
	return nil
}

func validateSchedule(schedule string) error {
	if strings.TrimSpace(schedule) == "" {
		return fmt.Errorf("spec.schedule is required")
	}
	if _, err := cron.ParseStandard(schedule); err != nil {
		return fmt.Errorf("spec.schedule is not a valid cron expression: %w", err)
	}
	return nil
}

func validatePVCSource(src *PVCSourceSpec) error {
	if src == nil || src.ClaimName == "" {
		return fmt.Errorf("spec.pvc.claimName is required for engine pvc")
	}
	if p := src.Path; p != "" {
		if strings.HasPrefix(p, "/") || slices.Contains(strings.Split(p, "/"), "..") {
			return fmt.Errorf("spec.pvc.path must be relative to the claim root without .. segments")
		}
		if strings.ContainsAny(p, "\n\r") {
			return fmt.Errorf("spec.pvc.path must not contain newlines")
		}
	}
	for _, e := range src.Excludes {
		// Patterns reach tar newline-separated (--exclude-from).
		if strings.TrimSpace(e) == "" || strings.ContainsAny(e, "\n\r") {
			return fmt.Errorf("spec.pvc.excludes entries must be non-empty single-line patterns")
		}
	}
	if sel := src.ConsumerSelector; sel != nil {
		if len(sel.MatchLabels) == 0 && len(sel.MatchExpressions) == 0 {
			return fmt.Errorf("spec.pvc.consumerSelector must set matchLabels or matchExpressions (empty matches every pod)")
		}
		if _, err := metav1.LabelSelectorAsSelector(sel); err != nil {
			return fmt.Errorf("spec.pvc.consumerSelector is invalid: %w", err)
		}
	}
	return nil
}

func validateRuntime(runtime *RuntimeSpec, persistence *PersistenceSpec) error {
	switch runtime.EffectiveMode() {
	case RuntimeModeCronJob:
		return nil
	case RuntimeModeCronJobWithVolumeHolder:
		if !persistenceEnabled(persistence) {
			return fmt.Errorf("spec.runtime.mode CronJobWithVolumeHolder requires spec.persistence.enabled")
		}
		return nil
	case RuntimeModePersistentPodWithTriggerJob:
		return fmt.Errorf("spec.runtime.mode PersistentPodWithTriggerJob is not implemented")
	case RuntimeModePersistentPodWithInPodCron:
		return fmt.Errorf("spec.runtime.mode PersistentPodWithInPodCron is not implemented")
	default:
		return fmt.Errorf("spec.runtime.mode %q is invalid", runtime.EffectiveMode())
	}
}

func persistenceEnabled(p *PersistenceSpec) bool {
	if p == nil || p.Enabled == nil {
		return true
	}
	return *p.Enabled
}

func validateJobPolicy(job *JobPolicy) error {
	if job == nil {
		return nil
	}
	switch job.ConcurrencyPolicy {
	case "", "Allow", "Forbid", "Replace":
	default:
		return fmt.Errorf("spec.job.concurrencyPolicy must be Allow, Forbid, or Replace")
	}
	switch job.RestartPolicy {
	case "", corev1.RestartPolicyOnFailure, corev1.RestartPolicyNever:
	default:
		return fmt.Errorf("spec.job.restartPolicy must be OnFailure or Never")
	}
	return nil
}
