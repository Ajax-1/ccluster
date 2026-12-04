/*
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: Apache-2.0
*/

package cp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	cclusternvidiacomv1alpha1 "github.com/NVIDIA/ccluster/api/ccluster/v1alpha1"
	argocdv1alpha1 "github.com/NVIDIA/ccluster/internal/api/argocd/v1alpha1"
	externaldnsv1alpha1 "github.com/NVIDIA/ccluster/internal/api/externaldns/v1alpha1"
	"github.com/NVIDIA/ccluster/internal/remote"
)

var _ = Describe("CCLInfraPlane Controller", func() {
	Context("When reconciling a resource", func() {
		const (
			resourceName    = "test-resource"
			secretName      = "test-resource-credentials"
			namespace       = defaultNamespace
			argoCDNamespace = "argocd"
			serverURL       = "https://infra.example.com:6443"
			repoURL         = "https://github.com/NVIDIA/ccluster"
			baseDomain      = "example.com"

			// domain is the plane's domain, derived from its name, namespace and the
			// operator's base domain.
			domain = resourceName + "." + namespace + "." + baseDomain

			// resyncPeriod differs from clusterConfigRetryInterval, so a spec can tell
			// which one a reconcile asked for.
			resyncPeriod = 7 * time.Minute

			// mirrorName is what the cluster is registered as: prefixed with the
			// namespace, because Argo CD's cluster names are global.
			mirrorName = namespace + "-" + resourceName

			// otherPlane is a second CCLInfraPlane in the namespace.
			otherPlane = "other-plane"
		)

		// credentials is the opaque payload the controller must clone byte for byte.
		// "name" deliberately disagrees with the CCLInfraPlane's name: the operator
		// owns that key and must overwrite it.
		credentials := map[string]string{
			"name":                                "a-name-the-operator-should-replace",
			argocdv1alpha1.ClusterSecretServerKey: serverURL,
			argocdv1alpha1.ClusterSecretConfigKey: `{"bearerToken":"fake-token"}`,
		}

		ctx := context.Background()

		typeNamespacedName := types.NamespacedName{
			Name:      resourceName,
			Namespace: namespace,
		}
		secretNamespacedName := types.NamespacedName{
			Name:      secretName,
			Namespace: namespace,
		}
		mirrorNamespacedName := types.NamespacedName{
			Name:      mirrorName,
			Namespace: argoCDNamespace,
		}
		// The namespace's AppProject, named after the namespace, in the Argo CD namespace.
		projectNamespacedName := types.NamespacedName{
			Name:      namespace,
			Namespace: argoCDNamespace,
		}

		// Built in BeforeEach: k8sClient does not exist until BeforeSuite has run.
		var reconciler *CCLInfraPlaneReconciler

		// remoteClient is what the reconciler's ClientFactory hands out for every
		// credentials Secret. It defaults to k8sClient: envtest itself plays the
		// infra-plane cluster, so the CCLClusterConfig lands beside the CCLInfraPlane.
		var remoteClient client.Client

		// watches records what the reconciler asks of its remote Watcher. The Registry
		// itself is tested in internal/remote; here only the calls matter.
		var watches *recordingWatcher

		clusterConfigKey := types.NamespacedName{Name: cclusternvidiacomv1alpha1.CCLClusterConfigName}

		// getClusterConfig returns the CCLClusterConfig on the "infra-plane cluster".
		getClusterConfig := func() *cclusternvidiacomv1alpha1.CCLClusterConfig {
			GinkgoHelper()

			config := &cclusternvidiacomv1alpha1.CCLClusterConfig{}
			Expect(k8sClient.Get(ctx, clusterConfigKey, config)).To(Succeed())
			return config
		}

		clusterConfigExists := func() bool {
			GinkgoHelper()

			err := k8sClient.Get(ctx, clusterConfigKey, &cclusternvidiacomv1alpha1.CCLClusterConfig{})
			if apierrors.IsNotFound(err) {
				return false
			}
			Expect(err).NotTo(HaveOccurred())
			return true
		}

		// reconcileKey reconciles the named CCLInfraPlane and asserts no error is returned.
		reconcileKey := func(key types.NamespacedName) {
			GinkgoHelper()

			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key})
			Expect(err).NotTo(HaveOccurred())
		}

		// reconcileAndGet reconciles the CCLInfraPlane, asserts no error is returned,
		// and returns the refreshed object.
		reconcileAndGet := func() *cclusternvidiacomv1alpha1.CCLInfraPlane {
			GinkgoHelper()

			reconcileKey(typeNamespacedName)

			refreshed := &cclusternvidiacomv1alpha1.CCLInfraPlane{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, refreshed)).To(Succeed())
			return refreshed
		}

		// settle reconciles until the finalizer has been added and the mirroring pass
		// has run. The first reconcile only writes the finalizer and returns.
		settle := func() *cclusternvidiacomv1alpha1.CCLInfraPlane {
			GinkgoHelper()

			reconcileAndGet()
			return reconcileAndGet()
		}

		// createInfraPlane creates a second CCLInfraPlane in the given namespace, for the
		// specs about a project shared between planes. Cleaned up by AfterEach.
		createInfraPlane := func(key types.NamespacedName) {
			GinkgoHelper()

			Expect(k8sClient.Create(ctx, &cclusternvidiacomv1alpha1.CCLInfraPlane{
				ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
				Spec: cclusternvidiacomv1alpha1.CCLInfraPlaneSpec{
					ClusterCredentialsRef: cclusternvidiacomv1alpha1.LocalObjectReference{
						Name: key.Name + "-credentials",
					},
				},
			})).To(Succeed())
		}

		// deleteAndFinalize deletes a CCLInfraPlane and runs the reconcile that clears
		// its finalizer, then waits for it to be gone.
		deleteAndFinalize := func(key types.NamespacedName) {
			GinkgoHelper()

			resource := &cclusternvidiacomv1alpha1.CCLInfraPlane{}
			Expect(k8sClient.Get(ctx, key, resource)).To(Succeed())
			Expect(k8sClient.Delete(ctx, resource)).To(Succeed())
			reconcileKey(key)
			Eventually(func() bool {
				return apierrors.IsNotFound(k8sClient.Get(ctx, key, resource))
			}).Should(BeTrue())
		}

		// getProject returns the namespace's AppProject.
		getProject := func(key types.NamespacedName) *argocdv1alpha1.AppProject {
			GinkgoHelper()

			project := &argocdv1alpha1.AppProject{}
			Expect(k8sClient.Get(ctx, key, project)).To(Succeed())
			return project
		}

		projectExists := func(key types.NamespacedName) bool {
			GinkgoHelper()

			err := k8sClient.Get(ctx, key, &argocdv1alpha1.AppProject{})
			if apierrors.IsNotFound(err) {
				return false
			}
			Expect(err).NotTo(HaveOccurred())
			return true
		}

		// createSecret creates the referenced source Secret with the given keys.
		createSecret := func(data map[string]string) {
			GinkgoHelper()

			Expect(k8sClient.Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      secretName,
					Namespace: namespace,
				},
				StringData: data,
			})).To(Succeed())
		}

		getCredentials := func() *corev1.Secret {
			GinkgoHelper()
			secret := &corev1.Secret{}
			Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: secretName}, secret)).To(Succeed())
			return secret
		}

		// getMirror returns the mirrored Secret in the Argo CD namespace.
		getMirror := func() *corev1.Secret {
			GinkgoHelper()

			mirror := &corev1.Secret{}
			Expect(k8sClient.Get(ctx, mirrorNamespacedName, mirror)).To(Succeed())
			return mirror
		}

		BeforeEach(func() {
			remoteClient = k8sClient
			watches = &recordingWatcher{}
			reconciler = &CCLInfraPlaneReconciler{
				Client:          k8sClient,
				Scheme:          k8sClient.Scheme(),
				ArgoCDNamespace: argoCDNamespace,
				CatalogRepoURL:  repoURL,
				RemoteClients: remote.ClientFactoryFunc(func(*corev1.Secret) (client.Client, error) {
					return remoteClient, nil
				}),
				RemoteWatches: watches,
				ResyncPeriod:  resyncPeriod,
				// The operator's own namespace in production. Specs about DNS move it.
				DNSEndpointNamespace: argoCDNamespace,
				// Off by default in production; the specs about DNS being off clear it.
				DNSEnabled: true,
				BaseDomain: baseDomain,
			}

			By("creating the Argo CD namespace")
			err := k8sClient.Create(ctx, &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{Name: argoCDNamespace},
			})
			if !apierrors.IsAlreadyExists(err) {
				Expect(err).NotTo(HaveOccurred())
			}

			By("creating the custom resource for the Kind CCLInfraPlane")
			Expect(k8sClient.Create(ctx, &cclusternvidiacomv1alpha1.CCLInfraPlane{
				ObjectMeta: metav1.ObjectMeta{
					Name:      resourceName,
					Namespace: namespace,
				},
				Spec: cclusternvidiacomv1alpha1.CCLInfraPlaneSpec{
					ClusterCredentialsRef: cclusternvidiacomv1alpha1.LocalObjectReference{
						Name: secretName,
					},
				},
			})).To(Succeed())
		})

		AfterEach(func() {
			By("Cleanup every CCLInfraPlane, running the finalizer of each")
			// envtest runs no garbage collector, so an object survives until the
			// controller drops its finalizer. Without this the next spec's Create
			// fails with AlreadyExists.
			for _, ns := range []string{namespace, argoCDNamespace} {
				var list cclusternvidiacomv1alpha1.CCLInfraPlaneList
				Expect(k8sClient.List(ctx, &list, client.InNamespace(ns))).To(Succeed())
				for i := range list.Items {
					deleteAndFinalize(client.ObjectKeyFromObject(&list.Items[i]))
				}
			}

			By("Cleanup the source and mirrored Secrets")
			for _, key := range []types.NamespacedName{secretNamespacedName, mirrorNamespacedName} {
				secret := &corev1.Secret{}
				if err := k8sClient.Get(ctx, key, secret); err == nil {
					Expect(k8sClient.Delete(ctx, secret)).To(Succeed())
				} else {
					Expect(client.IgnoreNotFound(err)).NotTo(HaveOccurred())
				}
			}

			By("Cleanup the CCLClusterConfig a spec left behind")
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &cclusternvidiacomv1alpha1.CCLClusterConfig{
				ObjectMeta: metav1.ObjectMeta{Name: cclusternvidiacomv1alpha1.CCLClusterConfigName},
			}))).To(Succeed())

			By("Cleanup any AppProject a spec left behind")
			var projects argocdv1alpha1.AppProjectList
			Expect(k8sClient.List(ctx, &projects, client.InNamespace(argoCDNamespace))).To(Succeed())
			for i := range projects.Items {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &projects.Items[i]))).To(Succeed())
			}
		})

		It("should report SecretNotFound and mirror nothing when the source Secret is missing", func() {
			infraPlane := settle()

			condition := apimeta.FindStatusCondition(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionAvailable)
			Expect(condition).NotTo(BeNil())
			Expect(condition.Status).To(Equal(metav1.ConditionFalse))
			Expect(condition.Reason).To(Equal(cclusternvidiacomv1alpha1.CCLInfraPlaneReasonSecretNotFound))

			Expect(apierrors.IsNotFound(
				k8sClient.Get(ctx, mirrorNamespacedName, &corev1.Secret{}))).To(BeTrue())

			By("reporting the derived domain without reaching the cluster")
			Expect(infraPlane.Status.Domain).To(Equal(domain))
			Expect(infraPlane.Status.ClusterConfig).To(BeNil())
		})

		// The project comes before the Secret: it exists for as long as any CCLInfraPlane
		// does, credentials or not, so a CCLComponentSet in the namespace always has one.
		It("should create the namespace's AppProject even before the credentials Secret exists", func() {
			settle()

			project := getProject(projectNamespacedName)

			By("confining the namespace's Applications to the catalog and its own clusters")
			Expect(project.Spec.SourceRepos).To(Equal([]string{repoURL}))
			Expect(project.Spec.SourceNamespaces).To(Equal([]string{namespace}))
			Expect(project.Spec.Destinations).To(Equal([]argocdv1alpha1.ApplicationDestination{
				{Server: "*", Namespace: "*"},
			}))
			Expect(project.Spec.PermitOnlyProjectScopedClusters).To(BeTrue())
			Expect(project.Spec.ClusterResourceWhitelist).To(Equal([]metav1.GroupKind{
				{Group: "*", Kind: "*"},
			}))

			By("stamping it as the operator's, for this namespace")
			Expect(project.Labels).To(HaveKeyWithValue(labelManagedBy, labelManagedByValue))
			Expect(project.Annotations).To(HaveKeyWithValue(annotationInfraPlaneNamespace, namespace))
		})

		It("should restore the AppProject after it drifts", func() {
			settle()

			By("loosening the AppProject by hand")
			project := getProject(projectNamespacedName)
			project.Spec.SourceRepos = []string{"*"}
			project.Spec.PermitOnlyProjectScopedClusters = false
			Expect(k8sClient.Update(ctx, project)).To(Succeed())

			reconcileAndGet()

			restored := getProject(projectNamespacedName)
			Expect(restored.Spec.SourceRepos).To(Equal([]string{repoURL}))
			Expect(restored.Spec.PermitOnlyProjectScopedClusters).To(BeTrue())
		})

		// sourceRepos is modelled and namespaceResourceBlacklist is not, so only the
		// first is visible to the comparison that decides whether to write. The write it
		// triggers replaces the whole spec, taking the second with it, and leaves the
		// status Argo CD owns in place - which a whole-object update would delete, since
		// the operator's AppProject type has no status at all.
		It("should replace the AppProject spec while preserving Argo CD status", func() {
			settle()
			project := getProject(projectNamespacedName)
			Expect(k8sClient.Patch(ctx, project, client.RawPatch(types.MergePatchType, []byte(`{
				"spec":{"sourceRepos":["*"],"namespaceResourceBlacklist":[{"group":"*","kind":"*"}]},
				"status":{"jwtTokensByRole":{"reader":{"items":[{"id":"test-id","iat":1}]}}}
			}`)))).To(Succeed())

			reconcileAndGet()
			raw := &unstructured.Unstructured{}
			raw.SetGroupVersionKind(argocdv1alpha1.GroupVersion.WithKind("AppProject"))
			Expect(k8sClient.Get(ctx, projectNamespacedName, raw)).To(Succeed())
			_, found, err := unstructured.NestedFieldNoCopy(raw.Object, "spec", "namespaceResourceBlacklist")
			Expect(err).NotTo(HaveOccurred())
			Expect(found).To(BeFalse())
			Expect(getProject(projectNamespacedName).Spec.SourceRepos).To(Equal([]string{repoURL}))
			tokens, found, err := unstructured.NestedSlice(raw.Object, "status", "jwtTokensByRole", "reader", "items")
			Expect(err).NotTo(HaveOccurred())
			Expect(found).To(BeTrue())
			Expect(tokens).To(Equal([]any{map[string]any{"id": "test-id", "iat": int64(1)}}))

			version := raw.GetResourceVersion()
			reconcileAndGet()
			Expect(getProject(projectNamespacedName).ResourceVersion).To(Equal(version))
		})

		// Argo CD refuses an AppProject that lists the Argo CD namespace itself in
		// sourceNamespaces, and Applications there may use any project anyway.
		It("should omit sourceNamespaces for a CCLInfraPlane in the Argo CD namespace", func() {
			key := types.NamespacedName{Name: "in-argocd", Namespace: argoCDNamespace}
			createInfraPlane(key)
			reconcileKey(key)
			reconcileKey(key)

			project := getProject(types.NamespacedName{Name: argoCDNamespace, Namespace: argoCDNamespace})
			Expect(project.Spec.SourceNamespaces).To(BeEmpty())
			Expect(project.Spec.SourceRepos).To(Equal([]string{repoURL}))
		})

		It("should report ProjectConflict for an AppProject claimed by another namespace", func() {
			createSecret(credentials)

			By("planting an AppProject stamped for a different namespace")
			Expect(k8sClient.Create(ctx, &argocdv1alpha1.AppProject{
				ObjectMeta: metav1.ObjectMeta{
					Name:        namespace,
					Namespace:   argoCDNamespace,
					Annotations: map[string]string{annotationInfraPlaneNamespace: otherNamespace},
				},
				Spec: argocdv1alpha1.AppProjectSpec{SourceRepos: []string{foreignValue}},
			})).To(Succeed())

			infraPlane := settle()

			condition := apimeta.FindStatusCondition(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionAvailable)
			Expect(condition).NotTo(BeNil())
			Expect(condition.Status).To(Equal(metav1.ConditionFalse))
			Expect(condition.Reason).To(Equal(cclusternvidiacomv1alpha1.CCLInfraPlaneReasonProjectConflict))

			By("leaving the foreign AppProject untouched and mirroring nothing")
			Expect(getProject(projectNamespacedName).Spec.SourceRepos).To(Equal([]string{foreignValue}))
			Expect(apierrors.IsNotFound(
				k8sClient.Get(ctx, mirrorNamespacedName, &corev1.Secret{}))).To(BeTrue())
		})

		It("should clone the Secret into the Argo CD namespace", func() {
			createSecret(credentials)

			infraPlane := settle()

			condition := apimeta.FindStatusCondition(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionAvailable)
			Expect(condition).NotTo(BeNil())
			Expect(condition.Status).To(Equal(metav1.ConditionTrue))
			Expect(condition.Reason).To(Equal(cclusternvidiacomv1alpha1.CCLInfraPlaneReasonClusterSecretCreated))
			Expect(infraPlane.Status.ObservedGeneration).To(Equal(infraPlane.Generation))

			source := &corev1.Secret{}
			Expect(k8sClient.Get(ctx, secretNamespacedName, source)).To(Succeed())

			mirror := getMirror()
			Expect(mirror.Type).To(Equal(source.Type))

			By("overwriting the Argo CD cluster name with the namespace-prefixed name")
			Expect(mirror.Data).To(HaveKeyWithValue("name", []byte(mirrorName)))

			By("scoping the cluster to the namespace's AppProject")
			Expect(mirror.Data).To(HaveKeyWithValue("project", []byte(namespace)))

			By("cloning every other key verbatim")
			for key, value := range source.Data {
				if key == "name" {
					continue
				}
				Expect(mirror.Data).To(HaveKeyWithValue(key, value))
			}
			Expect(mirror.Data).To(HaveLen(len(source.Data) + 1))

			Expect(mirror.Labels).To(HaveKeyWithValue(argocdv1alpha1.SecretTypeLabel, argocdv1alpha1.SecretTypeCluster))
			Expect(mirror.Annotations).To(HaveKeyWithValue(annotationInfraPlaneName, resourceName))
			Expect(mirror.Annotations).To(HaveKeyWithValue(annotationInfraPlaneNamespace, namespace))
		})

		It("should restore the mirrored Secret after it drifts", func() {
			createSecret(credentials)
			settle()

			By("corrupting the mirrored Secret")
			mirror := getMirror()
			mirror.Data[argocdv1alpha1.ClusterSecretConfigKey] = []byte("tampered")
			delete(mirror.Labels, argocdv1alpha1.SecretTypeLabel)
			Expect(k8sClient.Update(ctx, mirror)).To(Succeed())

			reconcileAndGet()

			source := &corev1.Secret{}
			Expect(k8sClient.Get(ctx, secretNamespacedName, source)).To(Succeed())

			restored := getMirror()
			Expect(restored.Data).To(HaveKeyWithValue(argocdv1alpha1.ClusterSecretConfigKey, source.Data[argocdv1alpha1.ClusterSecretConfigKey]))
			Expect(restored.Data).To(HaveKeyWithValue("name", []byte(mirrorName)))
			Expect(restored.Labels).To(HaveKeyWithValue(argocdv1alpha1.SecretTypeLabel, argocdv1alpha1.SecretTypeCluster))
		})

		It("should refuse to overwrite a Secret owned by another CCLInfraPlane", func() {
			createSecret(credentials)

			By("planting a mirrored Secret that belongs to a CCLInfraPlane in another namespace")
			Expect(k8sClient.Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      mirrorName,
					Namespace: argoCDNamespace,
					Annotations: map[string]string{
						annotationInfraPlaneName:      resourceName,
						annotationInfraPlaneNamespace: otherNamespace,
					},
				},
				StringData: map[string]string{argocdv1alpha1.ClusterSecretConfigKey: foreignValue},
			})).To(Succeed())

			infraPlane := settle()

			condition := apimeta.FindStatusCondition(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionAvailable)
			Expect(condition).NotTo(BeNil())
			Expect(condition.Status).To(Equal(metav1.ConditionFalse))
			Expect(condition.Reason).To(Equal(cclusternvidiacomv1alpha1.CCLInfraPlaneReasonClusterSecretConflict))

			Expect(getMirror().Data).To(HaveKeyWithValue(argocdv1alpha1.ClusterSecretConfigKey, []byte(foreignValue)))
		})

		It("should delete the mirrored Secret and the AppProject when the CCLInfraPlane is deleted", func() {
			createSecret(credentials)

			infraPlane := settle()
			Expect(controllerutil.ContainsFinalizer(infraPlane, finalizerName)).To(BeTrue())
			Expect(projectExists(projectNamespacedName)).To(BeTrue())

			Expect(k8sClient.Delete(ctx, infraPlane)).To(Succeed())
			reconcileKey(typeNamespacedName)

			Expect(apierrors.IsNotFound(
				k8sClient.Get(ctx, mirrorNamespacedName, &corev1.Secret{}))).To(BeTrue())
			Expect(projectExists(projectNamespacedName)).To(BeFalse())
			Expect(apierrors.IsNotFound(
				k8sClient.Get(ctx, typeNamespacedName, &cclusternvidiacomv1alpha1.CCLInfraPlane{}))).To(BeTrue())
		})

		// The project is shared: it belongs to the namespace, and goes only with the
		// last CCLInfraPlane out.
		It("should keep the AppProject while another CCLInfraPlane remains in the namespace", func() {
			other := types.NamespacedName{Name: otherPlane, Namespace: namespace}
			createInfraPlane(other)
			settle()
			reconcileKey(other)
			reconcileKey(other)

			By("deleting the first plane")
			deleteAndFinalize(typeNamespacedName)
			Expect(projectExists(projectNamespacedName)).To(BeTrue())

			By("deleting the last plane")
			deleteAndFinalize(other)
			Expect(projectExists(projectNamespacedName)).To(BeFalse())
		})

		It("should leave an AppProject claimed by another namespace in place on delete", func() {
			settle()

			By("re-stamping the AppProject for a different namespace")
			project := getProject(projectNamespacedName)
			project.Annotations[annotationInfraPlaneNamespace] = otherNamespace
			Expect(k8sClient.Update(ctx, project)).To(Succeed())

			deleteAndFinalize(typeNamespacedName)
			Expect(projectExists(projectNamespacedName)).To(BeTrue())
		})

		// The Secret watch is what makes the controller react to credentials changing
		// and to the mirror being tampered with. A bug here is silent: the operator
		// simply stops reconciling, and nothing else in the suite notices.
		It("should enqueue the CCLInfraPlane a mirrored Secret was created for", func() {
			requests := reconciler.infraPlanesForSecret(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      resourceName,
					Namespace: argoCDNamespace,
					Annotations: map[string]string{
						annotationInfraPlaneName:      resourceName,
						annotationInfraPlaneNamespace: namespace,
					},
				},
			})
			Expect(requests).To(ConsistOf(reconcile.Request{NamespacedName: typeNamespacedName}))
		})

		It("should enqueue the CCLInfraPlanes that reference a source Secret", func() {
			requests := reconciler.infraPlanesForSecret(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
			})
			Expect(requests).To(ConsistOf(reconcile.Request{NamespacedName: typeNamespacedName}))

			By("ignoring a Secret no CCLInfraPlane references")
			Expect(reconciler.infraPlanesForSecret(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "unreferenced", Namespace: namespace},
			})).To(BeEmpty())
		})

		// The fall-through: an un-annotated Secret in the Argo CD namespace is not a
		// mirror, so it is looked up by referrer instead. This is the branch a
		// refactor is most likely to break by returning early.
		It("should not enqueue anything for an unannotated Secret in the Argo CD namespace", func() {
			Expect(reconciler.infraPlanesForSecret(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "argocd-server-tls", Namespace: argoCDNamespace},
			})).To(BeEmpty())
		})

		// The AppProject watch is what repairs a project deleted or loosened by hand.
		It("should enqueue every CCLInfraPlane in the namespace an AppProject is named after", func() {
			other := types.NamespacedName{Name: otherPlane, Namespace: namespace}
			createInfraPlane(other)

			requests := reconciler.infraPlanesForProject(ctx, &argocdv1alpha1.AppProject{
				ObjectMeta: metav1.ObjectMeta{Name: namespace, Namespace: argoCDNamespace},
			})
			Expect(requests).To(ConsistOf(
				reconcile.Request{NamespacedName: typeNamespacedName},
				reconcile.Request{NamespacedName: other},
			))

			By("ignoring an AppProject outside the Argo CD namespace")
			Expect(reconciler.infraPlanesForProject(ctx, &argocdv1alpha1.AppProject{
				ObjectMeta: metav1.ObjectMeta{Name: namespace, Namespace: "elsewhere"},
			})).To(BeEmpty())

			By("ignoring an AppProject named after a namespace with no CCLInfraPlanes")
			Expect(reconciler.infraPlanesForProject(ctx, &argocdv1alpha1.AppProject{
				ObjectMeta: metav1.ObjectMeta{Name: "empty-namespace", Namespace: argoCDNamespace},
			})).To(BeEmpty())
		})

		// reconcileResult reconciles the CCLInfraPlane, asserts no error is returned, and
		// returns the result, for the specs about when the controller looks again.
		reconcileResult := func() reconcile.Result {
			GinkgoHelper()

			result, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			return result
		}

		// expectClusterConfigApplied asserts the ClusterConfigApplied condition's status
		// and reason, and that it was computed from the current generation.
		expectClusterConfigApplied := func(
			infraPlane *cclusternvidiacomv1alpha1.CCLInfraPlane,
			status metav1.ConditionStatus,
			reason string,
		) {
			GinkgoHelper()

			condition := apimeta.FindStatusCondition(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionClusterConfigApplied)
			Expect(condition).NotTo(BeNil())
			Expect(condition.Status).To(Equal(status))
			Expect(condition.Reason).To(Equal(reason))
			Expect(condition.ObservedGeneration).To(Equal(infraPlane.Generation))
		}

		// foreignDomain is the domain of a CCLClusterConfig the CCLInfraPlane under test did
		// not create.
		const foreignDomain = "other.example.com"

		// createForeignClusterConfig creates a CCLClusterConfig on the "infra-plane cluster"
		// that the CCLInfraPlane under test did not create, carrying annotations.
		createForeignClusterConfig := func(annotations map[string]string) {
			GinkgoHelper()

			Expect(k8sClient.Create(ctx, &cclusternvidiacomv1alpha1.CCLClusterConfig{
				ObjectMeta: metav1.ObjectMeta{
					Name:        cclusternvidiacomv1alpha1.CCLClusterConfigName,
					Annotations: annotations,
				},
				Spec: cclusternvidiacomv1alpha1.CCLClusterConfigSpec{Domain: foreignDomain},
			})).To(Succeed())
		}

		It("should reject a name that is not a DNS label, since the domain is derived from it", func() {
			// Both are valid object names, but neither makes one label of the domain.
			for _, invalid := range []string{"gpu.a", strings.Repeat("a", 64)} {
				err := k8sClient.Create(ctx, &cclusternvidiacomv1alpha1.CCLInfraPlane{
					ObjectMeta: metav1.ObjectMeta{Name: invalid, Namespace: namespace},
					Spec: cclusternvidiacomv1alpha1.CCLInfraPlaneSpec{
						ClusterCredentialsRef: cclusternvidiacomv1alpha1.LocalObjectReference{Name: secretName},
					},
				})
				Expect(apierrors.IsInvalid(err)).To(BeTrue(), "name %q: got %v", invalid, err)
				Expect(err.Error()).To(ContainSubstring("name must be a DNS label"))
			}
		})

		It("should write the CCLClusterConfig with the derived domain on the infra-plane cluster", func() {
			createSecret(credentials)

			infraPlane := settle()

			expectClusterConfigApplied(infraPlane, metav1.ConditionTrue, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonApplied)
			Expect(infraPlane.Status.ObservedCredentialsResourceVersion).To(Equal(getCredentials().ResourceVersion))
			condition := apimeta.FindStatusCondition(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionAvailable)
			Expect(condition).NotTo(BeNil())
			Expect(condition.Status).To(Equal(metav1.ConditionTrue))

			config := getClusterConfig()
			Expect(config.Spec.Domain).To(Equal(domain))
			Expect(infraPlane.Status.Domain).To(Equal(domain))
			Expect(config.Labels).To(HaveKeyWithValue(labelManagedBy, labelManagedByValue))
			Expect(config.Annotations).To(HaveKeyWithValue(annotationInfraPlaneName, resourceName))
			Expect(config.Annotations).To(HaveKeyWithValue(annotationInfraPlaneNamespace, namespace))

			By("resyncing periodically, as a safety net behind the watch")
			Expect(reconcileResult().RequeueAfter).To(Equal(resyncPeriod))
		})

		It("should record a new credentials version even when the condition remains True", func() {
			createSecret(credentials)
			initial := settle()
			source := getCredentials()
			source.Data[argocdv1alpha1.ClusterSecretServerKey] = []byte("https://rotated.example.com:6443")
			Expect(k8sClient.Update(ctx, source)).To(Succeed())
			Expect(source.ResourceVersion).NotTo(Equal(initial.Status.ObservedCredentialsResourceVersion))

			updated := reconcileAndGet()
			const conditionType = cclusternvidiacomv1alpha1.CCLInfraPlaneConditionClusterConfigApplied
			Expect(apimeta.FindStatusCondition(updated.Status.Conditions, conditionType)).To(
				Equal(apimeta.FindStatusCondition(initial.Status.Conditions, conditionType)))
			Expect(updated.Status.ObservedCredentialsResourceVersion).To(Equal(source.ResourceVersion))
		})

		It("should reject a stale status patch that would pair old success with new credentials", func() {
			createSecret(credentials)
			createForeignClusterConfig(nil)
			stale := settle()
			expectClusterConfigApplied(stale, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonConflict)
			Expect(stale.Status.ObservedCredentialsResourceVersion).To(Equal(getCredentials().ResourceVersion))
			previousFailure := *apimeta.FindStatusCondition(stale.Status.Conditions,
				cclusternvidiacomv1alpha1.CCLInfraPlaneConditionClusterConfigApplied)

			Expect(k8sClient.Delete(ctx, getClusterConfig())).To(Succeed())
			live := reconcileAndGet()
			expectClusterConfigApplied(live, metav1.ConditionTrue, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonApplied)

			source := getCredentials()
			source.Data[argocdv1alpha1.ClusterSecretServerKey] = []byte("https://rotated.example.com:6443")
			Expect(k8sClient.Update(ctx, source)).To(Succeed())
			Expect(source.ResourceVersion).NotTo(Equal(live.Status.ObservedCredentialsResourceVersion))
			err := reconciler.patchStatus(ctx, stale, nil, source.ResourceVersion, previousFailure)
			Expect(apierrors.IsConflict(err)).To(BeTrue(), "got %v", err)

			stored := &cclusternvidiacomv1alpha1.CCLInfraPlane{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, stored)).To(Succeed())
			Expect(stored.Status).To(Equal(live.Status))
		})

		DescribeTable("should handle a status write conflict", func(available bool, dnsErr error) {
			if available {
				createSecret(credentials)
			}
			before := settle()
			racing := *reconciler
			racing.DNSEnabled = false
			watchClient, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
			Expect(err).NotTo(HaveOccurred())
			racing.Client = interceptor.NewClient(watchClient, interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if _, ok := obj.(*externaldnsv1alpha1.DNSEndpoint); ok && dnsErr != nil {
						return dnsErr
					}
					if err := c.Get(ctx, key, obj, opts...); err != nil {
						return err
					}
					if plane, ok := obj.(*cclusternvidiacomv1alpha1.CCLInfraPlane); ok && key == typeNamespacedName {
						// Move the API server's version after this reconcile reads the plane.
						newer := plane.DeepCopy()
						newer.Annotations = map[string]string{"example.com/concurrent-write": "true"}
						return c.Update(ctx, newer)
					}
					return nil
				},
			})

			result, err := racing.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			stored := &cclusternvidiacomv1alpha1.CCLInfraPlane{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, stored)).To(Succeed())
			Expect(stored.ResourceVersion).NotTo(Equal(before.ResourceVersion))
			Expect(stored.Status).To(Equal(before.Status))
			if dnsErr != nil {
				Expect(errors.Is(err, dnsErr)).To(BeTrue(), "got %v", err)
				Expect(result).To(Equal(reconcile.Result{}))
				return
			}
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(statusConflictRetryInterval))
		},
			Entry("while available", true, nil),
			Entry("while unavailable", false, nil),
			Entry("with an independent DNS failure", false, errors.New("DNS lookup failed")),
		)

		It("should restore a CCLClusterConfig whose domain drifted, keeping its status", func() {
			createSecret(credentials)
			settle()

			By("the infra-plane operator writing status, and someone editing the domain")
			config := getClusterConfig()
			apimeta.SetStatusCondition(&config.Status.Conditions, metav1.Condition{
				Type: cclusternvidiacomv1alpha1.CCLClusterConfigConditionVerified, Status: metav1.ConditionTrue, Reason: cclusternvidiacomv1alpha1.CCLClusterConfigReasonComponentsVerified,
			})
			Expect(k8sClient.Status().Update(ctx, config)).To(Succeed())
			config = getClusterConfig()
			config.Spec.Domain = "drifted.example.com"
			Expect(k8sClient.Update(ctx, config)).To(Succeed())

			reconcileAndGet()

			restored := getClusterConfig()
			Expect(restored.Spec.Domain).To(Equal(domain))
			Expect(apimeta.IsStatusConditionTrue(restored.Status.Conditions, cclusternvidiacomv1alpha1.CCLClusterConfigConditionVerified)).To(BeTrue())
		})

		It("should restore the domain when the infra-plane operator writes status meanwhile", func() {
			createSecret(credentials)
			settle()
			config := getClusterConfig()
			config.Spec.Domain = "drifted.example.com"
			Expect(k8sClient.Update(ctx, config)).To(Succeed())

			By("writing status between the operator's read and its write, bumping the resourceVersion")
			watchClient, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
			Expect(err).NotTo(HaveOccurred())
			remoteClient = interceptor.NewClient(watchClient, interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if err := c.Get(ctx, key, obj, opts...); err != nil {
						return err
					}
					written := &cclusternvidiacomv1alpha1.CCLClusterConfig{}
					if err := c.Get(ctx, key, written); err != nil {
						return err
					}
					apimeta.SetStatusCondition(&written.Status.Conditions, metav1.Condition{
						Type: cclusternvidiacomv1alpha1.CCLClusterConfigConditionVerified, Status: metav1.ConditionTrue, Reason: cclusternvidiacomv1alpha1.CCLClusterConfigReasonComponentsVerified,
					})
					return c.Status().Update(ctx, written)
				},
			})

			infraPlane := reconcileAndGet()

			expectClusterConfigApplied(infraPlane, metav1.ConditionTrue, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonApplied)
			restored := getClusterConfig()
			Expect(restored.Spec.Domain).To(Equal(domain))
			Expect(apimeta.IsStatusConditionTrue(restored.Status.Conditions, cclusternvidiacomv1alpha1.CCLClusterConfigConditionVerified)).To(BeTrue())
		})

		It("should re-create a CCLClusterConfig deleted from the infra-plane cluster", func() {
			createSecret(credentials)
			settle()

			Expect(k8sClient.Delete(ctx, getClusterConfig())).To(Succeed())
			reconcileAndGet()

			Expect(getClusterConfig().Spec.Domain).To(Equal(domain))
		})

		It("should report Conflict for a CCLClusterConfig created by hand, and leave it in place", func() {
			createSecret(credentials)
			createForeignClusterConfig(nil)

			infraPlane := settle()

			expectClusterConfigApplied(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonConflict)
			config := getClusterConfig()
			Expect(config.Spec.Domain).To(Equal(foreignDomain))
			Expect(config.Annotations).NotTo(HaveKey(annotationInfraPlaneName))

			By("retrying every minute, behind the watch that reports its deletion")
			Expect(reconcileResult().RequeueAfter).To(Equal(clusterConfigRetryInterval))

			By("leaving it in place when the CCLInfraPlane is deleted")
			deleteAndFinalize(typeNamespacedName)
			Expect(getClusterConfig().Spec.Domain).To(Equal(foreignDomain))
		})

		It("should write the CCLClusterConfig once a conflicting one is deleted", func() {
			createSecret(credentials)
			createForeignClusterConfig(nil)
			expectClusterConfigApplied(settle(), metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonConflict)

			Expect(k8sClient.Delete(ctx, getClusterConfig())).To(Succeed())
			infraPlane := reconcileAndGet()

			expectClusterConfigApplied(infraPlane, metav1.ConditionTrue, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonApplied)
			config := getClusterConfig()
			Expect(config.Spec.Domain).To(Equal(domain))
			Expect(config.Annotations).To(HaveKeyWithValue(annotationInfraPlaneName, resourceName))
		})

		It("should report Conflict and leave a CCLClusterConfig owned by another CCLInfraPlane alone", func() {
			createSecret(credentials)
			createForeignClusterConfig(map[string]string{
				annotationInfraPlaneName:      otherPlane,
				annotationInfraPlaneNamespace: otherNamespace,
			})

			infraPlane := settle()

			expectClusterConfigApplied(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonConflict)
			condition := apimeta.FindStatusCondition(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionClusterConfigApplied)
			Expect(condition.Message).To(ContainSubstring("other-namespace/other-plane"))
			Expect(getClusterConfig().Spec.Domain).To(Equal(foreignDomain))
			Expect(reconcileResult().RequeueAfter).To(Equal(clusterConfigRetryInterval))

			By("still registering the cluster with Argo CD")
			Expect(apimeta.IsStatusConditionTrue(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionAvailable)).To(BeTrue())

			By("leaving it in place when the CCLInfraPlane is deleted")
			deleteAndFinalize(typeNamespacedName)
			Expect(getClusterConfig().Spec.Domain).To(Equal(foreignDomain))
		})

		It("should report CRDMissing when the infra-plane cluster does not serve CCLClusterConfig", func() {
			createSecret(credentials)

			By("handing out a client whose RESTMapper knows no kinds")
			var err error
			remoteClient, err = client.New(cfg, client.Options{
				Scheme: k8sClient.Scheme(),
				Mapper: apimeta.NewDefaultRESTMapper(nil),
			})
			Expect(err).NotTo(HaveOccurred())

			reconcileAndGet()
			Expect(reconcileResult().RequeueAfter).To(Equal(clusterConfigRetryInterval))
			infraPlane := reconcileAndGet()

			expectClusterConfigApplied(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonCRDMissing)
			Expect(apimeta.IsStatusConditionTrue(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionAvailable)).To(BeTrue())
			Expect(clusterConfigExists()).To(BeFalse())
		})

		It("should report ClusterUnreachable and retry when the infra-plane cluster refuses the connection", func() {
			createSecret(credentials)

			By("handing out a client for an address nothing listens on")
			var err error
			remoteClient, err = client.New(&rest.Config{
				Host:    "https://127.0.0.1:1",
				Timeout: remote.RequestTimeout,
			}, client.Options{Scheme: k8sClient.Scheme()})
			Expect(err).NotTo(HaveOccurred())

			reconcileAndGet()
			Expect(reconcileResult().RequeueAfter).To(Equal(clusterConfigRetryInterval))
			infraPlane := reconcileAndGet()

			expectClusterConfigApplied(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonClusterUnreachable)
			Expect(apimeta.IsStatusConditionTrue(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionAvailable)).To(BeTrue())

			By("still deleting the CCLInfraPlane")
			deleteAndFinalize(typeNamespacedName)
		})

		It("should report AccessDenied and retry when the infra-plane cluster refuses the credentials", func() {
			createSecret(credentials)
			watchClient, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
			Expect(err).NotTo(HaveOccurred())

			for _, refusal := range []error{
				apierrors.NewUnauthorized("token expired"),
				apierrors.NewForbidden(schema.GroupResource{
					Group: cclusternvidiacomv1alpha1.GroupVersion.Group, Resource: "cclclusterconfigs",
				}, cclusternvidiacomv1alpha1.CCLClusterConfigName, errors.New("no RBAC")),
			} {
				By("handing out a client whose every read is refused with " + refusal.Error())
				remoteClient = interceptor.NewClient(watchClient, interceptor.Funcs{
					Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
						return refusal
					},
				})

				reconcileAndGet()
				Expect(reconcileResult().RequeueAfter).To(Equal(clusterConfigRetryInterval))
				infraPlane := reconcileAndGet()

				expectClusterConfigApplied(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonAccessDenied)
				Expect(apimeta.IsStatusConditionTrue(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionAvailable)).To(BeTrue())
			}
		})

		It("should report Conflict when another CCLInfraPlane creates the CCLClusterConfig first", func() {
			createSecret(credentials)

			By("creating another plane's CCLClusterConfig between the operator's read and its create")
			watchClient, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
			Expect(err).NotTo(HaveOccurred())
			remoteClient = interceptor.NewClient(watchClient, interceptor.Funcs{
				Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					if _, ok := obj.(*cclusternvidiacomv1alpha1.CCLClusterConfig); ok && !clusterConfigExists() {
						createForeignClusterConfig(map[string]string{
							annotationInfraPlaneName:      otherPlane,
							annotationInfraPlaneNamespace: otherNamespace,
						})
					}
					return c.Create(ctx, obj, opts...)
				},
			})

			infraPlane := settle()

			expectClusterConfigApplied(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonConflict)
			config := getClusterConfig()
			Expect(config.Spec.Domain).To(Equal(foreignDomain))
			Expect(config.Annotations).To(HaveKeyWithValue(annotationInfraPlaneName, otherPlane))
		})

		It("should mark ClusterConfigApplied Unknown once the plane is no longer Available", func() {
			createSecret(credentials)
			expectClusterConfigApplied(settle(), metav1.ConditionTrue, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonApplied)

			By("deleting the credentials Secret")
			Expect(k8sClient.Delete(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
			})).To(Succeed())
			Expect(reconcileResult()).To(Equal(reconcile.Result{}))
			infraPlane := reconcileAndGet()

			condition := apimeta.FindStatusCondition(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionAvailable)
			Expect(condition).NotTo(BeNil())
			Expect(condition.Reason).To(Equal(cclusternvidiacomv1alpha1.CCLInfraPlaneReasonSecretNotFound))
			expectClusterConfigApplied(infraPlane, metav1.ConditionUnknown, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonNotAvailable)
			Expect(infraPlane.Status.ObservedCredentialsResourceVersion).To(BeEmpty())
		})

		// These go through the real SecretClientFactory, the one the operator runs with.
		Context("with the operator's ClientFactory", func() {
			BeforeEach(func() {
				reconciler.RemoteClients = remote.SecretClientFactory{Local: cfg, Scheme: k8sClient.Scheme()}
			})

			It("should write the CCLClusterConfig into its own cluster for a Secret without a server", func() {
				createSecret(map[string]string{argocdv1alpha1.ClusterSecretConfigKey: `{"tlsClientConfig":{"insecure":false}}`})

				infraPlane := settle()

				expectClusterConfigApplied(infraPlane, metav1.ConditionTrue, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonApplied)
				Expect(getClusterConfig().Spec.Domain).To(Equal(domain))

				By("deleting it with the CCLInfraPlane")
				deleteAndFinalize(typeNamespacedName)
				Expect(clusterConfigExists()).To(BeFalse())
			})

			It("should report UnsupportedCredentials for an exec plugin", func() {
				createSecret(map[string]string{
					argocdv1alpha1.ClusterSecretServerKey: serverURL,
					argocdv1alpha1.ClusterSecretConfigKey: `{"execProviderConfig":{"command":"gke-gcloud-auth-plugin"}}`,
				})

				infraPlane := settle()

				expectClusterConfigApplied(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonUnsupportedCredentials)
				Expect(reconcileResult().RequeueAfter).To(BeZero())
			})

			It("should report InvalidCredentials for a config that is not JSON", func() {
				createSecret(map[string]string{argocdv1alpha1.ClusterSecretServerKey: serverURL, argocdv1alpha1.ClusterSecretConfigKey: "{not json"})

				infraPlane := settle()

				expectClusterConfigApplied(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonInvalidCredentials)
				condition := apimeta.FindStatusCondition(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionClusterConfigApplied)
				Expect(condition.Message).NotTo(ContainSubstring("not json"))
			})

			It("should write the CCLClusterConfig through proxyUrl when set", func() {
				proxyURL, connects, closeProxy := startConnectProxy()
				DeferCleanup(closeProxy)

				envCfg := rest.CopyConfig(cfg)
				Expect(rest.LoadTLSFiles(envCfg)).To(Succeed())
				configJSON, err := json.Marshal(map[string]any{
					"bearerToken": envCfg.BearerToken,
					"username":    envCfg.Username,
					"password":    envCfg.Password,
					"proxyUrl":    proxyURL,
					"tlsClientConfig": map[string]any{
						"insecure":   envCfg.Insecure,
						"serverName": envCfg.ServerName,
						"caData":     envCfg.CAData,
						"certData":   envCfg.CertData,
						"keyData":    envCfg.KeyData,
					},
				})
				Expect(err).NotTo(HaveOccurred())
				createSecret(map[string]string{
					argocdv1alpha1.ClusterSecretServerKey: envCfg.Host,
					argocdv1alpha1.ClusterSecretConfigKey: string(configJSON),
				})

				infraPlane := settle()

				expectClusterConfigApplied(infraPlane, metav1.ConditionTrue, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonApplied)
				Expect(getClusterConfig().Spec.Domain).To(Equal(domain))
				Expect(connects.Load()).To(BeNumerically(">", 0))

				By("deleting it with the CCLInfraPlane")
				deleteAndFinalize(typeNamespacedName)
				Expect(clusterConfigExists()).To(BeFalse())
			})
		})

		It("should delete the CCLClusterConfig before the mirrored Secret when the CCLInfraPlane is deleted", func() {
			createSecret(credentials)
			settle()
			Expect(clusterConfigExists()).To(BeTrue())

			By("recording what still exists when the infra-plane cluster is asked to delete it")
			var mirrorPresent bool
			watchClient, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
			Expect(err).NotTo(HaveOccurred())
			remoteClient = interceptor.NewClient(watchClient, interceptor.Funcs{
				Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
					mirrorPresent = k8sClient.Get(ctx, mirrorNamespacedName, &corev1.Secret{}) == nil
					watches.record("delete CCLClusterConfig")
					return c.Delete(ctx, obj, opts...)
				},
			})

			deleteAndFinalize(typeNamespacedName)

			Expect(clusterConfigExists()).To(BeFalse())
			Expect(mirrorPresent).To(BeTrue(), "the mirrored Secret was deleted first")

			By("stopping the watch before deleting, so the deletion does not reconcile a plane going away")
			calls := watches.calls()
			Expect(calls).To(ContainElement("delete CCLClusterConfig"))
			stop := slices.Index(calls, "stop "+typeNamespacedName.String())
			Expect(stop).To(BeNumerically(">=", 0))
			Expect(stop).To(BeNumerically("<", slices.Index(calls, "delete CCLClusterConfig")))
			Expect(apierrors.IsNotFound(
				k8sClient.Get(ctx, mirrorNamespacedName, &corev1.Secret{}))).To(BeTrue())
		})

		It("should delete the CCLClusterConfig with the mirrored Secret once the source Secret is gone", func() {
			createSecret(credentials)
			settle()
			Expect(clusterConfigExists()).To(BeTrue())

			By("deleting the source Secret before the finalizer runs, as `ccluster unregister` does")
			var reachedWith []string
			reconciler.RemoteClients = remote.ClientFactoryFunc(func(secret *corev1.Secret) (client.Client, error) {
				reachedWith = append(reachedWith, secret.Namespace+"/"+secret.Name)
				return remoteClient, nil
			})
			Expect(k8sClient.Delete(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
			})).To(Succeed())

			deleteAndFinalize(typeNamespacedName)

			Expect(clusterConfigExists()).To(BeFalse())
			Expect(reachedWith).To(Equal([]string{mirrorNamespacedName.String()}))
		})

		It("should watch the infra-plane cluster with the plane's credentials", func() {
			createSecret(credentials)
			settle()

			Expect(watches.calls()).To(ContainElement("ensure " + typeNamespacedName.String() + " " + secretName))
		})

		It("should copy the CCLClusterConfig status into status.clusterConfig", func() {
			createSecret(credentials)
			infraPlane := settle()
			Expect(infraPlane.Status.ClusterConfig).NotTo(BeNil())
			Expect(infraPlane.Status.ClusterConfig.Conditions).To(BeEmpty())

			By("the infra-plane operator reporting on the cluster")
			config := getClusterConfig()
			config.Status.ObservedGeneration = config.Generation
			apimeta.SetStatusCondition(&config.Status.Conditions, metav1.Condition{
				Type: cclusternvidiacomv1alpha1.CCLClusterConfigConditionVerified, Status: metav1.ConditionFalse, Reason: cclusternvidiacomv1alpha1.CCLClusterConfigReasonComponentsNotVerified,
				Message: "keda: operator not ready",
			})
			config.Status.LoadBalancers = []cclusternvidiacomv1alpha1.LoadBalancerStatus{
				{Name: ingressLoadBalancer, IP: lbIP},
			}
			config.Status.Domain = config.Spec.Domain
			Expect(k8sClient.Status().Update(ctx, config)).To(Succeed())

			// The watch's event is what triggers this reconcile in the operator.
			infraPlane = reconcileAndGet()

			copied := infraPlane.Status.ClusterConfig
			Expect(copied).NotTo(BeNil())
			Expect(copied.ObservedGeneration).To(Equal(config.Generation))
			Expect(copied.Domain).To(Equal(domain))
			verified := apimeta.FindStatusCondition(copied.Conditions, cclusternvidiacomv1alpha1.CCLClusterConfigConditionVerified)
			Expect(verified).NotTo(BeNil())
			Expect(verified.Status).To(Equal(metav1.ConditionFalse))
			Expect(verified.Reason).To(Equal(cclusternvidiacomv1alpha1.CCLClusterConfigReasonComponentsNotVerified))
			Expect(verified.Message).To(Equal("keda: operator not ready"))
			Expect(copied.LoadBalancer(ingressLoadBalancer)).To(Equal(
				&cclusternvidiacomv1alpha1.LoadBalancerStatus{Name: ingressLoadBalancer, IP: lbIP}))

			By("keeping the CCLInfraPlane's own conditions separate")
			Expect(apimeta.FindStatusCondition(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLClusterConfigConditionVerified)).To(BeNil())
			Expect(apimeta.FindStatusCondition(copied.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionAvailable)).To(BeNil())
		})

		It("should keep the last copied status when the CCLClusterConfig can no longer be written", func() {
			createSecret(credentials)
			settle()
			config := getClusterConfig()
			apimeta.SetStatusCondition(&config.Status.Conditions, metav1.Condition{
				Type: cclusternvidiacomv1alpha1.CCLClusterConfigConditionVerified, Status: metav1.ConditionTrue, Reason: cclusternvidiacomv1alpha1.CCLClusterConfigReasonComponentsVerified,
			})
			Expect(k8sClient.Status().Update(ctx, config)).To(Succeed())
			reconcileAndGet()

			By("re-stamping the CCLClusterConfig for another CCLInfraPlane and changing its status")
			config = getClusterConfig()
			config.Annotations[annotationInfraPlaneName] = otherPlane
			Expect(k8sClient.Update(ctx, config)).To(Succeed())
			config = getClusterConfig()
			apimeta.SetStatusCondition(&config.Status.Conditions, metav1.Condition{
				Type: cclusternvidiacomv1alpha1.CCLClusterConfigConditionVerified, Status: metav1.ConditionFalse, Reason: "SomeoneElses",
			})
			Expect(k8sClient.Status().Update(ctx, config)).To(Succeed())

			infraPlane := reconcileAndGet()

			expectClusterConfigApplied(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonConflict)
			verified := apimeta.FindStatusCondition(infraPlane.Status.ClusterConfig.Conditions, cclusternvidiacomv1alpha1.CCLClusterConfigConditionVerified)
			Expect(verified).NotTo(BeNil())
			Expect(verified.Reason).To(Equal(cclusternvidiacomv1alpha1.CCLClusterConfigReasonComponentsVerified), "another plane's status was copied")
		})

		It("should stop watching when the credentials Secret goes away", func() {
			createSecret(credentials)
			settle()

			source := &corev1.Secret{}
			Expect(k8sClient.Get(ctx, secretNamespacedName, source)).To(Succeed())
			Expect(k8sClient.Delete(ctx, source)).To(Succeed())
			reconcileAndGet()

			Expect(watches.calls()).To(HaveExactElements(
				"ensure "+typeNamespacedName.String()+" "+secretName,
				"stop "+typeNamespacedName.String(),
			))
		})

		It("should stop watching a CCLInfraPlane that is gone without its finalizer", func() {
			missing := types.NamespacedName{Namespace: namespace, Name: "never-existed"}
			reconcileKey(missing)

			Expect(watches.calls()).To(HaveExactElements("stop " + missing.String()))
		})

		Context("publishing DNS", func() {
			const dnsNamespace = "external-dns"

			dnsEndpointKey := types.NamespacedName{Name: mirrorName, Namespace: dnsNamespace}

			BeforeEach(func() {
				reconciler.DNSEndpointNamespace = dnsNamespace

				err := k8sClient.Create(ctx, &corev1.Namespace{
					ObjectMeta: metav1.ObjectMeta{Name: dnsNamespace},
				})
				if !apierrors.IsAlreadyExists(err) {
					Expect(err).NotTo(HaveOccurred())
				}
				createSecret(credentials)
			})

			AfterEach(func() {
				// Runs after the outer AfterEach has finalized the CCLInfraPlanes, so it
				// only removes what a spec created itself or left to another plane.
				DeferCleanup(func() {
					var list externaldnsv1alpha1.DNSEndpointList
					Expect(k8sClient.List(ctx, &list, client.InNamespace(dnsNamespace))).To(Succeed())
					for i := range list.Items {
						Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &list.Items[i]))).To(Succeed())
					}
				})
			})

			// expectDNSReady asserts the DNSReady condition's status and reason, and
			// that it was computed from the current generation.
			expectDNSReady := func(
				infraPlane *cclusternvidiacomv1alpha1.CCLInfraPlane,
				status metav1.ConditionStatus,
				reason string,
			) {
				GinkgoHelper()

				condition := apimeta.FindStatusCondition(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionDNSReady)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(status), condition.Message)
				Expect(condition.Reason).To(Equal(reason), condition.Message)
				Expect(condition.ObservedGeneration).To(Equal(infraPlane.Generation))
			}

			// ingressName is the wildcard record pointing at the ingress LoadBalancer.
			ingressName := "*.ingress." + domain

			// reportLoadBalancers has the "infra-plane operator" report lbs, replacing
			// any it reported before, then reconciles as the watch's event would.
			reportLoadBalancers := func(lbs ...cclusternvidiacomv1alpha1.LoadBalancerStatus) *cclusternvidiacomv1alpha1.CCLInfraPlane {
				GinkgoHelper()

				config := getClusterConfig()
				config.Status.LoadBalancers = lbs
				Expect(k8sClient.Status().Update(ctx, config)).To(Succeed())
				return reconcileAndGet()
			}

			// reportIngress reports the ingress LoadBalancer alone, or none if lb is nil.
			reportIngress := func(lb *cclusternvidiacomv1alpha1.LoadBalancerStatus) *cclusternvidiacomv1alpha1.CCLInfraPlane {
				GinkgoHelper()

				if lb == nil {
					return reportLoadBalancers()
				}
				lb.Name = ingressLoadBalancer
				return reportLoadBalancers(*lb)
			}

			getDNSEndpoint := func() *externaldnsv1alpha1.DNSEndpoint {
				GinkgoHelper()

				dnsEndpoint := &externaldnsv1alpha1.DNSEndpoint{}
				Expect(k8sClient.Get(ctx, dnsEndpointKey, dnsEndpoint)).To(Succeed())
				return dnsEndpoint
			}

			dnsEndpointExists := func() bool {
				GinkgoHelper()

				err := k8sClient.Get(ctx, dnsEndpointKey, &externaldnsv1alpha1.DNSEndpoint{})
				if apierrors.IsNotFound(err) {
					return false
				}
				Expect(err).NotTo(HaveOccurred())
				return true
			}

			// externalDNSAccepts has "external-dns" record that it read the DNSEndpoint's
			// current generation, then reconciles as the DNSEndpoint watch's event would.
			externalDNSAccepts := func() *cclusternvidiacomv1alpha1.CCLInfraPlane {
				GinkgoHelper()

				dnsEndpoint := getDNSEndpoint()
				dnsEndpoint.Status.ObservedGeneration = dnsEndpoint.Generation
				Expect(k8sClient.Status().Update(ctx, dnsEndpoint)).To(Succeed())
				return reconcileAndGet()
			}

			It("should wait for the ingress LoadBalancer without writing a DNSEndpoint", func() {
				infraPlane := settle()

				expectDNSReady(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonLoadBalancerPending)
				Expect(dnsEndpointExists()).To(BeFalse())

				By("waiting for the CCLClusterConfig watch rather than polling")
				Expect(reconcileResult().RequeueAfter).To(Equal(resyncPeriod))
			})

			It("should point the wildcard record at the ingress IP and report when external-dns reads it", func() {
				settle()

				infraPlane := reportIngress(&cclusternvidiacomv1alpha1.LoadBalancerStatus{IP: lbIP})

				expectDNSReady(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonPending)
				dnsEndpoint := getDNSEndpoint()
				Expect(dnsEndpoint.Spec.Endpoints).To(HaveExactElements(externaldnsv1alpha1.Endpoint{
					DNSName: ingressName, RecordType: "A", Targets: []string{lbIP}, RecordTTL: 60,
				}))
				Expect(dnsEndpoint.Labels).To(HaveKeyWithValue(labelManagedBy, labelManagedByValue))
				Expect(dnsEndpoint.Annotations).To(HaveKeyWithValue(annotationInfraPlaneName, resourceName))
				Expect(dnsEndpoint.Annotations).To(HaveKeyWithValue(annotationInfraPlaneNamespace, namespace))

				infraPlane = externalDNSAccepts()

				expectDNSReady(infraPlane, metav1.ConditionTrue, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonPublished)
				condition := apimeta.FindStatusCondition(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionDNSReady)
				Expect(condition.Message).To(ContainSubstring(ingressName + " A 192.0.2.10"))

				By("staying Published across reconciles that change nothing")
				expectDNSReady(reconcileAndGet(), metav1.ConditionTrue, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonPublished)
			})

			It("should keep the records but report DNSReady Unknown, with its reason, while the plane is unavailable", func() {
				settle()
				reportIngress(&cclusternvidiacomv1alpha1.LoadBalancerStatus{IP: lbIP})
				infraPlane := externalDNSAccepts()
				expectDNSReady(infraPlane, metav1.ConditionTrue, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonPublished)
				published := apimeta.FindStatusCondition(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionDNSReady).Message

				By("deleting the credentials Secret")
				source := &corev1.Secret{}
				Expect(k8sClient.Get(ctx, secretNamespacedName, source)).To(Succeed())
				Expect(k8sClient.Delete(ctx, source)).To(Succeed())
				infraPlane = reconcileAndGet()

				Expect(apimeta.IsStatusConditionFalse(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionAvailable)).To(BeTrue())
				expectDNSReady(infraPlane, metav1.ConditionUnknown, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonPublished)
				condition := apimeta.FindStatusCondition(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionDNSReady)
				Expect(condition.Message).To(Equal(dnsNotUpdatedMessage + published))
				Expect(getDNSEndpoint().Spec.Endpoints).To(HaveLen(1), "the records were withdrawn")

				By("noting it once across reconciles")
				infraPlane = reconcileAndGet()
				condition = apimeta.FindStatusCondition(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionDNSReady)
				Expect(condition.Message).To(Equal(dnsNotUpdatedMessage + published))

				By("reporting Published again once the Secret is back")
				createSecret(credentials)
				expectDNSReady(reconcileAndGet(), metav1.ConditionTrue, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonPublished)
			})

			It("should leave DNSReady unset when the plane is unavailable from the start", func() {
				Expect(k8sClient.Delete(ctx, &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
				})).To(Succeed())
				infraPlane := settle()

				Expect(apimeta.IsStatusConditionFalse(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionAvailable)).To(BeTrue())
				Expect(apimeta.FindStatusCondition(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionDNSReady)).To(BeNil())
			})

			It("should point the wildcard record at the ingress hostname with a CNAME", func() {
				settle()

				reportIngress(&cclusternvidiacomv1alpha1.LoadBalancerStatus{Hostname: "lb-1.elb.example.net"})

				Expect(getDNSEndpoint().Spec.Endpoints).To(HaveExactElements(externaldnsv1alpha1.Endpoint{
					DNSName: ingressName, RecordType: "CNAME", Targets: []string{"lb-1.elb.example.net"}, RecordTTL: 60,
				}))
			})

			It("should point the wildcard record at an IPv6 ingress address with an AAAA record", func() {
				settle()

				reportIngress(&cclusternvidiacomv1alpha1.LoadBalancerStatus{IP: "2001:db8::10"})

				Expect(getDNSEndpoint().Spec.Endpoints).To(HaveExactElements(externaldnsv1alpha1.Endpoint{
					DNSName: ingressName, RecordType: "AAAA", Targets: []string{"2001:db8::10"}, RecordTTL: 60,
				}))
			})

			It("should point a record named after each LoadBalancer's label at it", func() {
				settle()

				infraPlane := reportLoadBalancers(
					cclusternvidiacomv1alpha1.LoadBalancerStatus{Name: apiLoadBalancer, Hostname: "lb-2.elb.example.net"},
					cclusternvidiacomv1alpha1.LoadBalancerStatus{Name: ingressLoadBalancer, IP: lbIP},
					cclusternvidiacomv1alpha1.LoadBalancerStatus{Name: "ssh"},
				)

				By("leaving out the one with no address yet")
				Expect(getDNSEndpoint().Spec.Endpoints).To(HaveExactElements(
					externaldnsv1alpha1.Endpoint{
						DNSName: "*.api." + domain, RecordType: "CNAME", Targets: []string{"lb-2.elb.example.net"}, RecordTTL: 60,
					},
					externaldnsv1alpha1.Endpoint{
						DNSName: ingressName, RecordType: "A", Targets: []string{lbIP}, RecordTTL: 60,
					},
				))
				expectDNSReady(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonPending)

				infraPlane = externalDNSAccepts()

				expectDNSReady(infraPlane, metav1.ConditionTrue, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonPublished)
				condition := apimeta.FindStatusCondition(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionDNSReady)
				Expect(condition.Message).To(ContainSubstring(
					"*.api." + domain + " CNAME lb-2.elb.example.net, " + ingressName + " A 192.0.2.10"))
			})

			It("should report a LoadBalancer whose name cannot be a DNS label, publishing the rest", func() {
				settle()

				infraPlane := reportLoadBalancers(
					cclusternvidiacomv1alpha1.LoadBalancerStatus{Name: "Bad_Name", IP: "192.0.2.30"},
				)

				expectDNSReady(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonInvalidLoadBalancer)
				Expect(dnsEndpointExists()).To(BeFalse())

				By("publishing the ingress beside it, still reporting the bad name")
				reportLoadBalancers(
					cclusternvidiacomv1alpha1.LoadBalancerStatus{Name: "Bad_Name", IP: "192.0.2.30"},
					cclusternvidiacomv1alpha1.LoadBalancerStatus{Name: ingressLoadBalancer, IP: lbIP},
				)
				Expect(getDNSEndpoint().Spec.Endpoints).To(HaveExactElements(externaldnsv1alpha1.Endpoint{
					DNSName: ingressName, RecordType: "A", Targets: []string{lbIP}, RecordTTL: 60,
				}))
				infraPlane = externalDNSAccepts()

				expectDNSReady(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonInvalidLoadBalancer)
				condition := apimeta.FindStatusCondition(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionDNSReady)
				Expect(condition.Message).To(ContainSubstring(`"Bad_Name"`))
			})

			It("should report a LoadBalancer whose address is not valid, copying it unchanged", func() {
				settle()

				reported := []cclusternvidiacomv1alpha1.LoadBalancerStatus{
					{Name: apiLoadBalancer, Hostname: "LB.example.com"},
					{Name: ingressLoadBalancer, IP: lbIP},
				}
				reportLoadBalancers(reported...)
				Expect(getDNSEndpoint().Spec.Endpoints).To(HaveExactElements(externaldnsv1alpha1.Endpoint{
					DNSName: ingressName, RecordType: "A", Targets: []string{lbIP}, RecordTTL: 60,
				}))
				infraPlane := externalDNSAccepts()

				expectDNSReady(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonInvalidLoadBalancer)
				condition := apimeta.FindStatusCondition(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionDNSReady)
				Expect(condition.Message).To(ContainSubstring(`hostname "LB.example.com" is not a DNS name`))
				Expect(infraPlane.Status.ClusterConfig.LoadBalancers).To(Equal(reported))
			})

			It("should report a LoadBalancer whose record name would be too long", func() {
				long := strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." +
					strings.Repeat("c", 63) + "." + strings.Repeat("d", 50) + ".com"

				endpoints, invalid := wildcardEndpoints(long, &cclusternvidiacomv1alpha1.CCLClusterConfigStatus{
					LoadBalancers: []cclusternvidiacomv1alpha1.LoadBalancerStatus{{Name: ingressLoadBalancer, IP: lbIP}},
				})

				Expect(endpoints).To(BeEmpty())
				Expect(invalid).To(HaveExactElements(ContainSubstring("longer than 253 characters")))
			})

			It("should follow a LoadBalancer whose address changes", func() {
				settle()
				reportIngress(&cclusternvidiacomv1alpha1.LoadBalancerStatus{IP: lbIP})
				externalDNSAccepts()

				infraPlane := reportIngress(&cclusternvidiacomv1alpha1.LoadBalancerStatus{IP: otherLBIP})

				expectDNSReady(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonPending)
				Expect(getDNSEndpoint().Spec.Endpoints[0].Targets).To(HaveExactElements(otherLBIP))
			})

			It("should restore a DNSEndpoint edited by hand", func() {
				settle()
				reportIngress(&cclusternvidiacomv1alpha1.LoadBalancerStatus{IP: lbIP})

				dnsEndpoint := getDNSEndpoint()
				dnsEndpoint.Spec.Endpoints[0].Targets = []string{"198.51.100.1"}
				Expect(k8sClient.Update(ctx, dnsEndpoint)).To(Succeed())
				reconcileAndGet()

				Expect(getDNSEndpoint().Spec.Endpoints[0].Targets).To(HaveExactElements(lbIP))
			})

			It("should withdraw the record when the ingress LoadBalancer goes away", func() {
				settle()
				reportIngress(&cclusternvidiacomv1alpha1.LoadBalancerStatus{IP: lbIP})
				Expect(dnsEndpointExists()).To(BeTrue())

				infraPlane := reportIngress(nil)

				expectDNSReady(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonLoadBalancerPending)
				Expect(dnsEndpointExists()).To(BeFalse())
			})

			It("should keep the record while the CCLClusterConfig can no longer be written", func() {
				settle()
				reportIngress(&cclusternvidiacomv1alpha1.LoadBalancerStatus{IP: lbIP})

				By("re-stamping the CCLClusterConfig for another CCLInfraPlane, dropping its LoadBalancer")
				config := getClusterConfig()
				config.Annotations[annotationInfraPlaneName] = otherPlane
				Expect(k8sClient.Update(ctx, config)).To(Succeed())
				config = getClusterConfig()
				config.Status.LoadBalancers = nil
				Expect(k8sClient.Status().Update(ctx, config)).To(Succeed())

				infraPlane := reconcileAndGet()

				expectClusterConfigApplied(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonConflict)
				Expect(getDNSEndpoint().Spec.Endpoints[0].Targets).To(HaveExactElements(lbIP))
			})

			It("should write the rest of the status before returning a DNSEndpoint error", func() {
				settle()
				reportIngress(&cclusternvidiacomv1alpha1.LoadBalancerStatus{IP: lbIP})

				By("moving the ingress while DNSEndpoints cannot be written")
				reconciler.DNSEndpointNamespace = "no-such-namespace"
				config := getClusterConfig()
				config.Status.LoadBalancers[0].IP = otherLBIP
				Expect(k8sClient.Status().Update(ctx, config)).To(Succeed())

				_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
				Expect(apierrors.IsNotFound(err)).To(BeTrue(), "%v", err)

				infraPlane := &cclusternvidiacomv1alpha1.CCLInfraPlane{}
				Expect(k8sClient.Get(ctx, typeNamespacedName, infraPlane)).To(Succeed())
				expectDNSReady(infraPlane, metav1.ConditionUnknown, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonDNSEndpointError)
				expectClusterConfigApplied(infraPlane, metav1.ConditionTrue, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonApplied)
				Expect(infraPlane.Status.ClusterConfig.LoadBalancers[0].IP).To(Equal(otherLBIP))
			})

			It("should report DNSEndpointCRDMissing, leaving the retry to the resync, when external-dns is not installed", func() {
				settle()
				watchClient, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
				Expect(err).NotTo(HaveOccurred())
				noDNSEndpoints := func(obj client.Object) error {
					if _, ok := obj.(*externaldnsv1alpha1.DNSEndpoint); ok {
						return &apimeta.NoKindMatchError{GroupKind: externaldnsv1alpha1.GroupVersion.WithKind("DNSEndpoint").GroupKind()}
					}
					return nil
				}
				reconciler.Client = interceptor.NewClient(watchClient, interceptor.Funcs{
					Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if err := noDNSEndpoints(obj); err != nil {
							return err
						}
						return c.Get(ctx, key, obj, opts...)
					},
					Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
						if err := noDNSEndpoints(obj); err != nil {
							return err
						}
						return c.Create(ctx, obj, opts...)
					},
				})

				infraPlane := reportIngress(&cclusternvidiacomv1alpha1.LoadBalancerStatus{IP: lbIP})

				expectDNSReady(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonDNSEndpointCRDMissing)
				Expect(reconcileResult().RequeueAfter).To(Equal(resyncPeriod))

				By("deleting the plane all the same")
				deleteAndFinalize(typeNamespacedName)
			})

			It("should refuse to overwrite a DNSEndpoint owned by another CCLInfraPlane", func() {
				Expect(k8sClient.Create(ctx, &externaldnsv1alpha1.DNSEndpoint{
					ObjectMeta: metav1.ObjectMeta{
						Name: dnsEndpointKey.Name, Namespace: dnsNamespace,
						Annotations: map[string]string{
							annotationInfraPlaneName:      otherPlane,
							annotationInfraPlaneNamespace: otherNamespace,
						},
					},
					Spec: externaldnsv1alpha1.DNSEndpointSpec{Endpoints: []externaldnsv1alpha1.Endpoint{{
						DNSName: "*.other.example.com", RecordType: "A", Targets: []string{"198.51.100.1"},
					}}},
				})).To(Succeed())
				settle()

				infraPlane := reportIngress(&cclusternvidiacomv1alpha1.LoadBalancerStatus{IP: lbIP})

				expectDNSReady(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonDNSEndpointConflict)
				Expect(getDNSEndpoint().Spec.Endpoints[0].DNSName).To(Equal("*.other.example.com"))

				By("leaving it in place when the CCLInfraPlane is deleted")
				deleteAndFinalize(typeNamespacedName)
				Expect(dnsEndpointExists()).To(BeTrue())
			})

			It("should delete the DNSEndpoint when the CCLInfraPlane is deleted", func() {
				settle()
				reportIngress(&cclusternvidiacomv1alpha1.LoadBalancerStatus{IP: lbIP})
				Expect(dnsEndpointExists()).To(BeTrue())

				deleteAndFinalize(typeNamespacedName)

				Expect(dnsEndpointExists()).To(BeFalse())
				Expect(clusterConfigExists()).To(BeFalse())
			})

			It("should enqueue the CCLInfraPlane a DNSEndpoint was written for", func() {
				owned := &externaldnsv1alpha1.DNSEndpoint{ObjectMeta: metav1.ObjectMeta{
					Name: dnsEndpointKey.Name, Namespace: dnsNamespace,
					Annotations: map[string]string{
						annotationInfraPlaneName:      resourceName,
						annotationInfraPlaneNamespace: namespace,
					},
				}}
				Expect(reconciler.infraPlanesForDNSEndpoint(ctx, owned)).To(HaveExactElements(
					reconcile.Request{NamespacedName: typeNamespacedName}))

				By("ignoring one in another namespace, and one without annotations")
				elsewhere := owned.DeepCopy()
				elsewhere.Namespace = namespace
				Expect(reconciler.infraPlanesForDNSEndpoint(ctx, elsewhere)).To(BeEmpty())
				Expect(reconciler.infraPlanesForDNSEndpoint(ctx, &externaldnsv1alpha1.DNSEndpoint{
					ObjectMeta: metav1.ObjectMeta{Name: "unowned", Namespace: dnsNamespace},
				})).To(BeEmpty())
			})

			It("should write no DNSEndpoint and report DNSDisabled with DNS publishing off", func() {
				reconciler.DNSEnabled = false
				settle()

				infraPlane := reportIngress(&cclusternvidiacomv1alpha1.LoadBalancerStatus{IP: lbIP})

				expectDNSReady(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonDNSDisabled)
				Expect(dnsEndpointExists()).To(BeFalse())
				Expect(apimeta.IsStatusConditionTrue(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionClusterConfigApplied)).To(BeTrue())
			})

			It("should delete the DNSEndpoint written earlier, without reading it from the cache, once DNS publishing is off", func() {
				settle()
				reportIngress(&cclusternvidiacomv1alpha1.LoadBalancerStatus{IP: lbIP})
				Expect(dnsEndpointExists()).To(BeTrue())

				By("restarting the operator without --dns-enabled")
				watchClient, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
				Expect(err).NotTo(HaveOccurred())
				reconciler.DNSEnabled = false
				reconciler.APIReader = k8sClient
				reconciler.Client = interceptor.NewClient(watchClient, interceptor.Funcs{
					Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if _, ok := obj.(*externaldnsv1alpha1.DNSEndpoint); ok {
							return errors.New("read a DNSEndpoint through the cache")
						}
						return c.Get(ctx, key, obj, opts...)
					},
				})
				infraPlane := reconcileAndGet()

				expectDNSReady(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonDNSDisabled)
				Expect(dnsEndpointExists()).To(BeFalse())
			})

			It("should delete the DNSEndpoint with DNS publishing off while the plane is unavailable", func() {
				settle()
				reportIngress(&cclusternvidiacomv1alpha1.LoadBalancerStatus{IP: lbIP})
				Expect(dnsEndpointExists()).To(BeTrue())

				By("deleting the credentials Secret and turning DNS publishing off")
				Expect(k8sClient.Delete(ctx, &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
				})).To(Succeed())
				reconciler.DNSEnabled = false
				infraPlane := reconcileAndGet()

				Expect(apimeta.IsStatusConditionFalse(infraPlane.Status.Conditions, cclusternvidiacomv1alpha1.CCLInfraPlaneConditionAvailable)).To(BeTrue())
				expectDNSReady(infraPlane, metav1.ConditionFalse, cclusternvidiacomv1alpha1.CCLInfraPlaneReasonDNSDisabled)
				Expect(dnsEndpointExists()).To(BeFalse())
			})
		})
	})
})

// recordingWatcher is a remote.Watcher that only records the calls made to it, in order.
type recordingWatcher struct {
	mu  sync.Mutex
	log []string
}

func (w *recordingWatcher) Ensure(plane types.NamespacedName, secret *corev1.Secret) {
	w.record("ensure " + plane.String() + " " + secret.Name)
}

func (w *recordingWatcher) Stop(plane types.NamespacedName) {
	w.record("stop " + plane.String())
}

func (w *recordingWatcher) Source() source.TypedSource[reconcile.Request] {
	return source.Func(func(context.Context, workqueue.TypedRateLimitingInterface[reconcile.Request]) error {
		return nil
	})
}

func (w *recordingWatcher) record(call string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.log = append(w.log, call)
}

func (w *recordingWatcher) calls() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.log)
}

// startConnectProxy runs a minimal HTTP CONNECT proxy that tunnels connections to their
// requested host, counting how many tunnels were opened. Call the returned close function
// to tear down both the listener and any hijacked tunnel connections.
func startConnectProxy() (proxyURL string, connects *atomic.Int32, closeProxy func()) {
	var (
		count atomic.Int32
		mu    sync.Mutex
		conns []net.Conn
	)
	track := func(c net.Conn) {
		mu.Lock()
		conns = append(conns, c)
		mu.Unlock()
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT required", http.StatusMethodNotAllowed)
			return
		}
		upstream, err := net.DialTimeout("tcp", r.Host, 5*time.Second)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			_ = upstream.Close()
			http.Error(w, "hijacking unsupported", http.StatusInternalServerError)
			return
		}
		clientConn, _, err := hj.Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		count.Add(1)
		track(upstream)
		track(clientConn)
		_, _ = io.WriteString(clientConn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		tunnel := func(dst, src net.Conn) {
			defer func() {
				_ = dst.Close()
				_ = src.Close()
			}()
			_, _ = io.Copy(dst, src)
		}
		go tunnel(upstream, clientConn)
		go tunnel(clientConn, upstream)
	}))
	return server.URL, &count, func() {
		mu.Lock()
		active := slices.Clone(conns)
		mu.Unlock()
		for _, c := range active {
			_ = c.Close()
		}
		server.Close()
	}
}
