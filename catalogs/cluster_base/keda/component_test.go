/*
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: Apache-2.0
*/

package keda

import (
	"context"
	"strings"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	apiregistrationv1 "k8s.io/kube-aggregator/pkg/apis/apiregistration/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	cclusternvidiacomv1alpha1 "github.com/NVIDIA/ccluster/api/ccluster/v1alpha1"
)

var scaledObjectCRD = &apiextensionsv1.CustomResourceDefinition{
	ObjectMeta: metav1.ObjectMeta{Name: "scaledobjects.keda.sh"},
}

// externalMetrics returns the external metrics APIService, with an Available condition
// of status unless status is "".
func externalMetrics(status apiregistrationv1.ConditionStatus, reason, message string) *apiregistrationv1.APIService {
	svc := &apiregistrationv1.APIService{ObjectMeta: metav1.ObjectMeta{Name: "v1beta1.external.metrics.k8s.io"}}
	if status != "" {
		svc.Status.Conditions = []apiregistrationv1.APIServiceCondition{{
			Type: apiregistrationv1.Available, Status: status, Reason: reason, Message: message,
		}}
	}
	return svc
}

// operatorLease returns KEDA's operator Lease in namespace, held by holder ("" for
// released), with a 15-second duration, renewed age ago.
func operatorLease(namespace, holder string, age time.Duration) *coordinationv1.Lease {
	return &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "operator.keda.sh"},
		Spec: coordinationv1.LeaseSpec{
			HolderIdentity:       new(holder),
			LeaseDurationSeconds: new(int32(15)),
			RenewTime:            &metav1.MicroTime{Time: time.Now().Add(-age)},
		},
	}
}

// TestVerify needs all three: the ScaledObject API the deployments render, a running
// operator to turn them into HPAs, and the external metrics API those HPAs read.
func TestVerify(t *testing.T) {
	tests := []struct {
		name    string
		objects []client.Object
		want    string // "" means "expect nil"; otherwise a prefix of the error
	}{
		{
			name: "all present",
			objects: []client.Object{scaledObjectCRD, operatorLease("keda", "keda-operator-abc", time.Second),
				externalMetrics(apiregistrationv1.ConditionTrue, "Passed", "")},
		},
		{
			// KEDA installed in another namespace: the Lease follows the operator.
			name: "another namespace",
			objects: []client.Object{scaledObjectCRD, operatorLease("autoscaling", "keda-operator-abc", time.Second),
				externalMetrics(apiregistrationv1.ConditionTrue, "Passed", "")},
		},
		{
			// The operator is down while the metrics server is still Available.
			name: "operator Lease stale",
			objects: []client.Object{scaledObjectCRD, operatorLease("keda", "keda-operator-abc", time.Hour),
				externalMetrics(apiregistrationv1.ConditionTrue, "Passed", "")},
			want: "no controller holds Lease operator.keda.sh: Lease keda/operator.keda.sh last renewed at ",
		},
		{
			// An operator that stops cleanly releases its Lease.
			name: "operator Lease released",
			objects: []client.Object{scaledObjectCRD, operatorLease("keda", "", time.Second),
				externalMetrics(apiregistrationv1.ConditionTrue, "Passed", "")},
			want: "no controller holds Lease operator.keda.sh: Lease keda/operator.keda.sh has no holder",
		},
		{
			name:    "no operator Lease",
			objects: []client.Object{scaledObjectCRD, externalMetrics(apiregistrationv1.ConditionTrue, "Passed", "")},
			want:    "no Lease operator.keda.sh found in any namespace",
		},
		{
			name: "not installed",
			want: "CustomResourceDefinition scaledobjects.keda.sh not found",
		},
		{
			// Another server of the external metrics API is not KEDA.
			name:    "external metrics without KEDA",
			objects: []client.Object{externalMetrics(apiregistrationv1.ConditionTrue, "Passed", "")},
			want:    "CustomResourceDefinition scaledobjects.keda.sh not found",
		},
		{
			name:    "no APIService",
			objects: []client.Object{scaledObjectCRD, operatorLease("keda", "keda-operator-abc", time.Second)},
			want:    "APIService v1beta1.external.metrics.k8s.io not found",
		},
		{
			// KEDA's metrics server is down or unreachable.
			name: "APIService unavailable",
			objects: []client.Object{scaledObjectCRD, operatorLease("keda", "keda-operator-abc", time.Second),
				externalMetrics(apiregistrationv1.ConditionFalse,
					"MissingEndpoints", "endpoints for service/keda-operator-metrics-apiserver in \"keda\" have no addresses")},
			want: "APIService v1beta1.external.metrics.k8s.io not available: MissingEndpoints: " +
				"endpoints for service/keda-operator-metrics-apiserver in \"keda\" have no addresses",
		},
		{
			name: "APIService without an Available condition yet",
			objects: []client.Object{scaledObjectCRD, operatorLease("keda", "keda-operator-abc", time.Second),
				externalMetrics("", "", "")},
			want: "APIService v1beta1.external.metrics.k8s.io not available",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			for _, add := range []func(*runtime.Scheme) error{
				apiextensionsv1.AddToScheme, apiregistrationv1.AddToScheme, coordinationv1.AddToScheme,
			} {
				if err := add(scheme); err != nil {
					t.Fatal(err)
				}
			}
			// VerifyLeaseRenewed lists Leases by metadata.name, which the fake client
			// filters only through an index.
			r := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tt.objects...).
				WithIndex(&coordinationv1.Lease{}, "metadata.name", func(o client.Object) []string {
					return []string{o.GetName()}
				}).Build()
			err := Verify(context.Background(), r, cclusternvidiacomv1alpha1.CCLClusterConfigSpec{})
			switch {
			case tt.want == "" && err != nil:
				t.Fatalf("want nil, got %v", err)
			case tt.want != "" && (err == nil || !strings.HasPrefix(err.Error(), tt.want)):
				t.Fatalf("want %q, got %v", tt.want, err)
			}
		})
	}
}
