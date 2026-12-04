/*
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: Apache-2.0
*/

package cli

import (
	"context"
	"fmt"
	"io"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"

	"github.com/spf13/cobra"

	cclusternvidiacomv1alpha1 "github.com/NVIDIA/ccluster/api/ccluster/v1alpha1"
	"github.com/NVIDIA/ccluster/pkg/cclclient"
)

// What register creates on the infra plane. Argo CD deploys charts that install CRDs,
// namespaces and other cluster-scoped objects, so its credentials are cluster-admin, the
// same rights `argocd cluster add` grants its argocd-manager ServiceAccount.
const (
	serviceAccountNamespace = "kube-system"
	serviceAccountName      = "ccluster-manager"
	tokenSecretName         = "ccluster-manager-token"
	clusterRoleBindingName  = "ccluster-manager"
	clusterRoleName         = "cluster-admin"
)

// How long register waits for the token controller to fill in the token Secret. Tests
// shorten both.
var (
	tokenTimeout      = 30 * time.Second
	tokenPollInterval = time.Second
)

// How long register waits for the control plane to write the cluster's CCLClusterConfig.
// It is longer than the operator's one-minute retry of a failed write, so register run
// again after a fix, such as installing the ccluster-ip chart, sees that retry. Tests
// shorten both.
var (
	clusterConfigTimeout      = 2 * time.Minute
	clusterConfigPollInterval = 2 * time.Second
)

type registerOptions struct {
	namespace         string
	infraPlaneContext string
	server            string
}

func newRegisterCommand() *cobra.Command {
	var opts registerOptions
	cmd := &cobra.Command{
		Use:   "register NAME --namespace NAMESPACE --infra-plane CONTEXT",
		Short: "Register a cluster with the control plane.",
		Long: `Register a cluster with the control plane.

The control plane is the one saved by ccluster init. On the infra plane, named by
--infra-plane, creates the ServiceAccount kube-system/ccluster-manager, binds it to
cluster-admin, and reads its long-lived token. On the control plane, applies the Secret
NAME-credentials carrying that token and the cluster CA, and the CCLInfraPlane NAME
pointing at it. The control-plane operator derives the cluster's domain,
NAME.NAMESPACE.<base domain>, and writes it to the infra plane's CCLClusterConfig, so
NAME must be a DNS label. The control plane checks the CCLInfraPlane first, so a NAME it
refuses creates nothing on the infra plane. Re-running reuses the same token.

register waits for ClusterConfigApplied=True for the submitted credentials, then prints
the domain. After two minutes it reports the result for those credentials, or says the
control plane has yet to report on them. The CCLInfraPlane stays, so you can fix the cause
and run register again.

Pass --server when the kubeconfig's address is not reachable from the control plane, for
example a kind cluster, whose kubeconfig points at 127.0.0.1.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkNamespace(opts.namespace); err != nil {
				return err
			}
			cmd.SilenceUsage = true
			return runRegister(cmd.Context(), cmd.OutOrStdout(), args[0], opts)
		},
	}
	flags := cmd.Flags()
	flags.StringVarP(&opts.namespace, "namespace", "n", "",
		"Control-plane namespace for the CCLInfraPlane and its credentials Secret; created if it does not exist.")
	flags.StringVar(&opts.infraPlaneContext, "infra-plane", "",
		"Kubeconfig context of the infra-plane cluster to register.")
	flags.StringVar(&opts.server, "server", "",
		"Infra-plane API server URL that Argo CD in the control plane connects to. "+
			"Defaults to the infra-plane context's server in the kubeconfig.")
	for _, name := range []string{"namespace", "infra-plane"} {
		_ = cmd.MarkFlagRequired(name)
	}
	return cmd
}

func runRegister(ctx context.Context, out io.Writer, name string, opts registerOptions) error {
	client, err := controlPlaneClient(opts.namespace)
	if err != nil {
		return err
	}
	infraConfig, err := restConfig(opts.infraPlaneContext)
	if err != nil {
		return err
	}

	// The API server checks the plane, NAME included, before anything is created on the
	// infra plane, so a plane it would refuse leaves no cluster-admin token behind.
	if err := client.EnsureNamespace(ctx); err != nil {
		return apiError(err)
	}
	if err := client.CheckInfraPlane(ctx, name); err != nil {
		return apiError(err)
	}

	infra, err := kubernetes.NewForConfig(infraConfig)
	if err != nil {
		return err
	}
	token, caCert, err := clusterAdminToken(ctx, infra)
	if err != nil {
		return apiError(err)
	}
	server := opts.server
	if server == "" {
		server = infraConfig.Host
	}

	plane, credentialsVersion, err := client.ApplyInfraPlaneWithCredentialsVersion(ctx, cclclient.InfraPlaneOptions{
		Name:        name,
		Server:      server,
		BearerToken: token,
		CACert:      caCert,
		ServerName:  infraConfig.ServerName,
	})
	if err != nil {
		return apiError(err)
	}
	_, _ = fmt.Fprintf(out, "Applied CCLInfraPlane %s/%s for %s; waiting for the control plane to reach the cluster\n",
		plane.Namespace, plane.Name, server)

	plane, err = waitForClusterConfig(ctx, client, name, server, credentialsVersion)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "Registered CCLInfraPlane %s/%s; its domain is %s\n",
		plane.Namespace, plane.Name, plane.Status.Domain)
	return nil
}

// waitForClusterConfig waits for ClusterConfigApplied=True for the submitted
// credentials version. Even a current False can recover before the timeout.
func waitForClusterConfig(
	ctx context.Context,
	client *cclclient.Client,
	name, server, credentialsVersion string,
) (*cclusternvidiacomv1alpha1.CCLInfraPlane, error) {
	var plane *cclusternvidiacomv1alpha1.CCLInfraPlane
	// Each Get runs under ctx, not the poll's deadline, as in clusterAdminToken.
	err := wait.PollUntilContextTimeout(ctx, clusterConfigPollInterval, clusterConfigTimeout, true,
		func(context.Context) (bool, error) {
			var err error
			if plane, err = client.GetInfraPlane(ctx, name); err != nil {
				return false, err
			}
			return plane.Status.ObservedCredentialsResourceVersion == credentialsVersion &&
				apimeta.IsStatusConditionTrue(plane.Status.Conditions,
					cclusternvidiacomv1alpha1.CCLInfraPlaneConditionClusterConfigApplied), nil
		})
	if wait.Interrupted(err) && ctx.Err() == nil {
		return nil, clusterConfigError(plane, server, credentialsVersion)
	}
	if err != nil {
		return nil, apiError(err)
	}
	return plane, nil
}

// clusterConfigError reports the condition only if it describes the submitted credentials.
func clusterConfigError(plane *cclusternvidiacomv1alpha1.CCLInfraPlane, server, credentialsVersion string) error {
	conditionType := cclusternvidiacomv1alpha1.CCLInfraPlaneConditionClusterConfigApplied
	condition := apimeta.FindStatusCondition(plane.Status.Conditions, conditionType)
	prefix := fmt.Sprintf("CCLInfraPlane %s/%s is applied, but after %s",
		plane.Namespace, plane.Name, clusterConfigTimeout)
	current := plane.Status.ObservedCredentialsResourceVersion == credentialsVersion
	if !current {
		available := apimeta.FindStatusCondition(plane.Status.Conditions,
			cclusternvidiacomv1alpha1.CCLInfraPlaneConditionAvailable)
		if available != nil && available.Status == metav1.ConditionFalse {
			return fmt.Errorf("%s Available is False (%s): %s", prefix, available.Reason, available.Message)
		}
	}
	if condition != nil && current {
		return fmt.Errorf("%s %s is %s (%s): %s; "+
			"if the control plane cannot reach %s, run register again with --server set to an address it can reach",
			prefix, conditionType, condition.Status, condition.Reason, condition.Message, server)
	}
	detail := fmt.Sprintf("the control plane has not reported %s for the submitted credentials.", conditionType)
	if condition == nil {
		detail = fmt.Sprintf("it has no %s condition; is the ccluster-cp operator running?", conditionType)
	}
	if !current {
		detail += " An older control-plane operator or CCLInfraPlane CRD may omit the credentials version, " +
			"or another write may have superseded the credentials Secret."
	}
	return fmt.Errorf("%s %s", prefix, detail)
}

// clusterAdminToken creates the cluster-admin ServiceAccount and its token Secret, and
// returns the token and the cluster's CA, PEM, as the token controller copies it into the
// Secret.
//
// Each object that already exists is kept, so a second registration of the same cluster
// returns the same token.
func clusterAdminToken(ctx context.Context, kube kubernetes.Interface) (string, []byte, error) {
	if _, err := kube.CoreV1().ServiceAccounts(serviceAccountNamespace).Create(ctx,
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{
			Name: serviceAccountName, Namespace: serviceAccountNamespace,
		}}, metav1.CreateOptions{}); ignoreAlreadyExists(err) != nil {
		return "", nil, err
	}
	if _, err := kube.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: clusterRoleBindingName},
		RoleRef: rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName,
			Kind:     "ClusterRole",
			Name:     clusterRoleName,
		},
		Subjects: []rbacv1.Subject{{
			Kind:      rbacv1.ServiceAccountKind,
			Name:      serviceAccountName,
			Namespace: serviceAccountNamespace,
		}},
	}, metav1.CreateOptions{}); ignoreAlreadyExists(err) != nil {
		return "", nil, err
	}
	// ServiceAccounts no longer get a token Secret of their own, but the token controller
	// still fills in one created with this type and annotation.
	secrets := kube.CoreV1().Secrets(serviceAccountNamespace)
	if _, err := secrets.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:        tokenSecretName,
			Namespace:   serviceAccountNamespace,
			Annotations: map[string]string{corev1.ServiceAccountNameKey: serviceAccountName},
		},
		Type: corev1.SecretTypeServiceAccountToken,
	}, metav1.CreateOptions{}); ignoreAlreadyExists(err) != nil {
		return "", nil, err
	}

	var token, caCert []byte
	// Each Get runs under ctx, not the poll's deadline: a request the deadline cuts short,
	// or that client-go's rate limiter refuses to start because it would pass the
	// deadline, fails with an error of its own rather than the poll's timeout.
	err := wait.PollUntilContextTimeout(ctx, tokenPollInterval, tokenTimeout, true,
		func(context.Context) (bool, error) {
			secret, err := secrets.Get(ctx, tokenSecretName, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			token = secret.Data[corev1.ServiceAccountTokenKey]
			caCert = secret.Data[corev1.ServiceAccountRootCAKey]
			return len(token) > 0 && len(caCert) > 0, nil
		})
	if wait.Interrupted(err) && ctx.Err() == nil {
		return "", nil, fmt.Errorf("secret %s/%s was not given a token within %s",
			serviceAccountNamespace, tokenSecretName, tokenTimeout)
	}
	if err != nil {
		return "", nil, err
	}
	return string(token), caCert, nil
}

func ignoreAlreadyExists(err error) error {
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	return err
}
