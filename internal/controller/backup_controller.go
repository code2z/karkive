package controller

import (
	"context"
	"fmt"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"

	karkivev1alpha1 "github.com/mahdidarabi/KArkive/api/v1alpha1"
	"github.com/mahdidarabi/KArkive/internal/config"
	"github.com/mahdidarabi/KArkive/internal/resources"
)

const (
	secretRequeue = 30 * time.Second
	sourceRequeue = 30 * time.Second
	holderRequeue = 10 * time.Second
	// conflictRequeue retries after the informer cache catches up.
	conflictRequeue = time.Second
)

// requiredBackupDBSecretKeys are skipped for engine pvc (no database login).
var requiredBackupDBSecretKeys = []string{
	"username",
	"password",
}

var requiredBackupS3SecretKeys = []string{
	"s3_access_key",
	"s3_secret_key",
}

// BackupReconciler reconciles a Backup object into ConfigMap + PVC + CronJob.
type BackupReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder
	Config   config.Config
	// APIReader reads Job pods for status.lastObject without caching every pod. Nil falls back to Client (tests).
	APIReader client.Reader
}

func (r *BackupReconciler) podReader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

// +kubebuilder:rbac:groups=karkive.io,resources=backups,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=karkive.io,resources=backups/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=karkive.io,resources=backups/finalizers,verbs=update
// +kubebuilder:rbac:groups=batch,resources=cronjobs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=core,resources=configmaps,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=core,resources=persistentvolumeclaims,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=core,resources=secrets,verbs=get;list;watch
// +kubebuilder:rbac:groups=core,resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=core,resources=pods,verbs=get;list

func (r *BackupReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	res, err := r.reconcile(ctx, req)
	return requeueOnConflict(ctx, res, err)
}

func (r *BackupReconciler) reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	backup := &karkivev1alpha1.Backup{}
	if err := r.Get(ctx, req.NamespacedName, backup); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !backup.DeletionTimestamp.IsZero() {
		logger.Info("Backup is deleting; not recreating owned resources")
		return ctrl.Result{}, nil
	}

	if !resources.EngineImplemented(backup.Spec.Engine) {
		engine := resources.EffectiveEngine(backup.Spec.Engine)
		msg := fmt.Sprintf("engine %q is not implemented", engine)
		logger.Info(msg)
		return ctrl.Result{}, r.setStatus(ctx, backup, karkivev1alpha1.BackupPhaseUnsupported, metav1.ConditionFalse, "UnsupportedEngine", msg, corev1.EventTypeWarning, nil, "")
	}

	if err := karkivev1alpha1.ValidateBackupSpec(backup.Spec); err != nil {
		return ctrl.Result{}, r.setStatus(ctx, backup, karkivev1alpha1.BackupPhaseError, metav1.ConditionFalse, "InvalidSpec", err.Error(), corev1.EventTypeWarning, nil, "")
	}

	if err := r.ensureSecret(ctx, backup); err != nil {
		if apierrors.IsNotFound(err) {
			msg := fmt.Sprintf("secret %q not found", backup.Spec.SecretRef.Name)
			if statusErr := r.setStatus(ctx, backup, karkivev1alpha1.BackupPhasePending, metav1.ConditionFalse, "SecretNotFound", msg, corev1.EventTypeWarning, nil, ""); statusErr != nil {
				return ctrl.Result{}, statusErr
			}
			return ctrl.Result{RequeueAfter: secretRequeue}, nil
		}
		// Requeue: the controller does not watch Secrets, and a Secret that is missing a key is usually still being updated (a SealedSecret unsealed after the CR that needs the new key was applied).
		if statusErr := r.setStatus(ctx, backup, karkivev1alpha1.BackupPhaseError, metav1.ConditionFalse, "SecretInvalid", err.Error(), corev1.EventTypeWarning, nil, ""); statusErr != nil {
			return ctrl.Result{}, statusErr
		}
		return ctrl.Result{RequeueAfter: secretRequeue}, nil
	}

	owned := resources.BackupOwnedName(backup)
	if resources.IsPVCBackup(backup) {
		if err := r.checkSourcePVC(ctx, backup, owned); err != nil {
			if apierrors.IsNotFound(err) {
				msg := fmt.Sprintf("source PVC %q not found", backup.Spec.PVC.ClaimName)
				if statusErr := r.setStatus(ctx, backup, karkivev1alpha1.BackupPhasePending, metav1.ConditionFalse, "SourcePVCNotFound", msg, corev1.EventTypeWarning, nil, ""); statusErr != nil {
					return ctrl.Result{}, statusErr
				}
				return ctrl.Result{RequeueAfter: sourceRequeue}, nil
			}
			return ctrl.Result{}, r.setStatus(ctx, backup, karkivev1alpha1.BackupPhaseError, metav1.ConditionFalse, "SourcePVCInvalid", err.Error(), corev1.EventTypeWarning, nil, "")
		}
	}

	holderName := resources.VolumeHolderName(owned)
	needHolder := resources.NeedsVolumeHolder(backup.Spec.Runtime)
	cron, err := ensureOwned(ctx, r.Client, r.Scheme, ownedResources{
		Owner:        backup,
		Name:         owned,
		Persistence:  backup.Spec.Persistence,
		Labels:       resources.BackupLabels(backup),
		VolumeHolder: needHolder,
		HolderName:   holderName,
		MutateConfigMap: func(cm *corev1.ConfigMap) error {
			return resources.MutateBackupConfigMap(cm, backup, r.Config)
		},
		MutateCronJob: func(cj *batchv1.CronJob) {
			resources.MutateBackupCronJob(cj, backup, r.Config)
		},
		MutateVolumeHolder: func(deploy *appsv1.Deployment) {
			resources.MutateVolumeHolderDeployment(deploy, resources.VolumeHolderSpec{
				Name:      holderName,
				Labels:    resources.WithRuntimeRole(resources.BackupLabels(backup), resources.RuntimeRoleVolumeHolder),
				Selector:  resources.VolumeHolderMatchLabels(resources.KindBackup, backup.Name),
				ClaimName: owned,
				MountPath: resources.BackupVolumeMountPath(backup),
				Images:    backup.Spec.Images,
				Affinity:  resources.RequiredPodAffinity(resources.PVCConsumerAffinityTerms(backup)...),
			}, r.Config)
		},
	})
	if err != nil {
		return ctrl.Result{}, r.fail(ctx, backup, ownedReason(err), err)
	}
	if err := deleteLegacyOwned(ctx, r.Client, backup, owned); err != nil {
		return ctrl.Result{}, r.fail(ctx, backup, "LegacyCleanupError", err)
	}

	statusHolder := ""
	if needHolder {
		statusHolder = holderName
		deploy := &appsv1.Deployment{}
		if err := r.Get(ctx, client.ObjectKey{Namespace: backup.Namespace, Name: holderName}, deploy); err != nil {
			return ctrl.Result{}, r.fail(ctx, backup, "VolumeHolderError", err)
		}
		if !volumeHolderAvailable(deploy) {
			msg := fmt.Sprintf("waiting for volume holder Deployment %s", holderName)
			if statusErr := r.setStatus(ctx, backup, karkivev1alpha1.BackupPhasePending, metav1.ConditionFalse, "VolumeHolderNotReady", msg, corev1.EventTypeNormal, cron, statusHolder); statusErr != nil {
				return ctrl.Result{}, statusErr
			}
			return ctrl.Result{RequeueAfter: holderRequeue}, nil
		}
	}

	msg := fmt.Sprintf("CronJob %s is synced", cron.Name)
	return ctrl.Result{}, r.setStatus(ctx, backup, karkivev1alpha1.BackupPhaseReady, metav1.ConditionTrue, "Synced", msg, corev1.EventTypeNormal, cron, statusHolder)
}

func (r *BackupReconciler) fail(ctx context.Context, backup *karkivev1alpha1.Backup, reason string, err error) error {
	if apierrors.IsConflict(err) {
		return err // retried by Reconcile; not a failure worth reporting
	}
	if statusErr := r.setStatus(ctx, backup, karkivev1alpha1.BackupPhaseError, metav1.ConditionFalse, reason, err.Error(), corev1.EventTypeWarning, nil, ""); statusErr != nil {
		return statusErr
	}
	return err
}

func (r *BackupReconciler) ensureSecret(ctx context.Context, backup *karkivev1alpha1.Backup) error {
	secret := &corev1.Secret{}
	key := client.ObjectKey{Namespace: backup.Namespace, Name: backup.Spec.SecretRef.Name}
	if err := r.Get(ctx, key, secret); err != nil {
		return err
	}
	// Encryption key: gpg_passphrase (gpg, default) or age_recipient (age public key).
	required := []string{resources.BackupEncryptionSecretKey(backup)}
	if !resources.IsPVCBackup(backup) {
		required = append(append([]string{}, requiredBackupDBSecretKeys...), required...)
	}
	for _, k := range required {
		if _, ok := secret.Data[k]; !ok {
			return fmt.Errorf("secret %q is missing key %q", secret.Name, k)
		}
	}
	if backup.Spec.S3.EnabledOrDefault() {
		for _, k := range requiredBackupS3SecretKeys {
			if _, ok := secret.Data[k]; !ok {
				return fmt.Errorf("secret %q is missing key %q", secret.Name, k)
			}
		}
	}
	return nil
}

// checkSourcePVC verifies the engine pvc claim exists and can be mounted
// next to its consumer. NotFound is returned unwrapped so the caller requeues.
func (r *BackupReconciler) checkSourcePVC(ctx context.Context, backup *karkivev1alpha1.Backup, owned string) error {
	claim := backup.Spec.PVC.ClaimName
	if claim == owned {
		return fmt.Errorf("spec.pvc.claimName %q is this Backup's own scratch PVC", claim)
	}
	pvc := &corev1.PersistentVolumeClaim{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: backup.Namespace, Name: claim}, pvc); err != nil {
		return err
	}
	for _, mode := range pvc.Spec.AccessModes {
		if mode == corev1.ReadWriteOncePod {
			return fmt.Errorf("source PVC %q is ReadWriteOncePod; a backup pod cannot mount it next to its consumer", claim)
		}
	}
	return nil
}

func (r *BackupReconciler) setStatus(
	ctx context.Context,
	backup *karkivev1alpha1.Backup,
	phase string,
	ready metav1.ConditionStatus,
	reason, message, eventType string,
	cron *batchv1.CronJob,
	holderName string,
) error {
	specChanged := generationChanged(backup.Generation, backup.Status.ObservedGeneration, backup.Status.Phase)
	phaseChanged := backup.Status.Phase != phase
	newLastJob := lastJobStatus(ctx, r.Client, backup.Namespace, resources.LabelBackupName, backup.Name, resources.KindBackup)
	lastJobChanged := !lastJobEqual(backup.Status.LastJob, newLastJob)
	newLastObject := backup.Status.LastObject
	if resources.IsStreamBackup(backup) {
		newLastObject = lastObjectStatus(ctx, r.podReader(), backup.Namespace, backup.Status.LastObject, newLastJob)
	}
	lastObjectChanged := !lastObjectEqual(backup.Status.LastObject, newLastObject)
	backup.Status.LastObject = newLastObject

	cronChanged := false
	if cron != nil {
		cronChanged = backup.Status.CronJobName != cron.Name ||
			!metaTimeEqual(backup.Status.LastScheduleTime, cron.Status.LastScheduleTime) ||
			!metaTimeEqual(backup.Status.LastSuccessfulTime, cron.Status.LastSuccessfulTime)
		backup.Status.CronJobName = cron.Name
		backup.Status.LastScheduleTime = cron.Status.LastScheduleTime
		backup.Status.LastSuccessfulTime = cron.Status.LastSuccessfulTime
	}
	holderChanged := backup.Status.VolumeHolderName != holderName
	backup.Status.VolumeHolderName = holderName

	readyChanged := meta.SetStatusCondition(&backup.Status.Conditions, metav1.Condition{
		Type:               karkivev1alpha1.ConditionReady,
		Status:             ready,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: backup.Generation,
	})
	succeededChanged := setJobSucceededCondition(&backup.Status.Conditions, karkivev1alpha1.ConditionBackupSucceeded, backup.Generation, newLastJob)
	condChanged := readyChanged || succeededChanged
	backup.Status.LastJob = newLastJob
	backup.Status.Phase = phase
	backup.Status.ObservedGeneration = backup.Generation

	if r.Recorder != nil && shouldRecordEvent(eventType, specChanged, phaseChanged, readyChanged) {
		r.Recorder.Event(backup, eventType, reason, message)
	}
	if !statusNeedsPatch(specChanged, phaseChanged, condChanged, lastJobChanged || lastObjectChanged, cronChanged || holderChanged) {
		return nil
	}
	return r.Status().Update(ctx, backup)
}

func (r *BackupReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&karkivev1alpha1.Backup{}).
		Owns(&batchv1.CronJob{}).
		Owns(&corev1.ConfigMap{}).
		Owns(&corev1.PersistentVolumeClaim{}).
		Owns(&appsv1.Deployment{}).
		Watches(&batchv1.Job{}, handler.EnqueueRequestsFromMapFunc(mapJobToOwner(resources.KindBackup, resources.LabelBackupName))).
		Complete(r)
}
