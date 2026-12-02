package controller

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	karkivev1alpha1 "github.com/mahdidarabi/KArkive/api/v1alpha1"
)

// Secrets are not watched, so a Secret that is missing a key must be checked again on a timer: a SealedSecret often unseals after the CR that needs its new key.
func TestBackupReconcile_SecretInvalidRequeuesAndRecovers(t *testing.T) {
	backup := testBackupCR()
	backup.Spec.Encryption = ageEncryption()
	secret := testBackupSecret() // gpg_passphrase only, no age_recipient yet
	scheme := testScheme(t)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(backup, secret).
		WithStatusSubresource(&karkivev1alpha1.Backup{}, &appsv1.Deployment{}).Build()
	r := &BackupReconciler{Client: c, Scheme: scheme, Recorder: record.NewFakeRecorder(16)}
	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: backup.Name, Namespace: backup.Namespace}}

	res, err := r.Reconcile(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.RequeueAfter != secretRequeue {
		t.Fatalf("RequeueAfter=%v, want %v", res.RequeueAfter, secretRequeue)
	}
	updated := &karkivev1alpha1.Backup{}
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(backup), updated); err != nil {
		t.Fatal(err)
	}
	assertSecretInvalid(t, updated.Status.Conditions, updated.Status.Phase, karkivev1alpha1.BackupPhaseError, "age_recipient")

	// The SealedSecret controller adds the key; the next timed reconcile picks it up.
	if err := c.Update(context.Background(), ageBackupSecret(secretFrom(t, c, secret))); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(backup), updated); err != nil {
		t.Fatal(err)
	}
	assertBackupReady(t, updated)
}

func TestRestoreReconcile_SecretInvalidRequeues(t *testing.T) {
	restore := testRestoreCR()
	restore.Spec.Encryption = ageEncryption()
	scheme := testScheme(t)
	jobSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "restore-creds", Namespace: "backup"},
		Data:       map[string][]byte{"s3_access_key": []byte("ak"), "s3_secret_key": []byte("sk"), "gpg_passphrase": []byte("pgp")},
	}
	pgSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "postgres", Namespace: "backup"},
		Data:       map[string][]byte{"password": []byte("secret")}, // no username yet
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(restore, jobSecret, pgSecret).
		WithStatusSubresource(&karkivev1alpha1.Restore{}).Build()
	r := &RestoreReconciler{Client: c, Scheme: scheme, Recorder: record.NewFakeRecorder(16)}
	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: restore.Name, Namespace: restore.Namespace}}

	res, err := r.Reconcile(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.RequeueAfter != secretRequeue {
		t.Fatalf("SecretInvalid: RequeueAfter=%v, want %v", res.RequeueAfter, secretRequeue)
	}

	// Job Secret fixed, target Secret still missing a key: TargetSecretInvalid requeues too.
	jobSecret = secretFrom(t, c, jobSecret)
	jobSecret.Data["age_identity"] = []byte(testAgeIdentity)
	if err := c.Update(context.Background(), jobSecret); err != nil {
		t.Fatal(err)
	}
	res, err = r.Reconcile(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	updated := &karkivev1alpha1.Restore{}
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(restore), updated); err != nil {
		t.Fatal(err)
	}
	if res.RequeueAfter != secretRequeue || updated.Status.Phase != karkivev1alpha1.RestorePhaseError {
		t.Fatalf("TargetSecretInvalid: RequeueAfter=%v phase=%q", res.RequeueAfter, updated.Status.Phase)
	}

	pgSecret = secretFrom(t, c, pgSecret)
	pgSecret.Data["username"] = []byte("postgres")
	if err := c.Update(context.Background(), pgSecret); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(restore), updated); err != nil {
		t.Fatal(err)
	}
	if updated.Status.Phase != karkivev1alpha1.RestorePhaseReady {
		t.Fatalf("phase=%q conditions=%v", updated.Status.Phase, updated.Status.Conditions)
	}
}

func secretFrom(t *testing.T, c client.Client, s *corev1.Secret) *corev1.Secret {
	t.Helper()
	got := &corev1.Secret{}
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(s), got); err != nil {
		t.Fatal(err)
	}
	return got
}
