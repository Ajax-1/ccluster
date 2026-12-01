/*
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: Apache-2.0
*/

// Package keda describes the values of catalogs/cluster_base/keda.
package keda

import (
	"context"

	"sigs.k8s.io/controller-runtime/pkg/client"

	cclusternvidiacomv1alpha1 "github.com/NVIDIA/ccluster/api/ccluster/v1alpha1"
	"github.com/NVIDIA/ccluster/catalogs"
)

const (
	// Name is the component's name in a CCLComponentSet, and the key its values
	// nest under.
	Name = "keda"
	// Chart is the chart directory, relative to the repository root.
	Chart = "catalogs/cluster_base/keda"
)

// Values is the top-level values document for catalogs/cluster_base/keda.
type Values struct {
	Keda *ChartValues `json:"keda,omitempty"`
}

// ChartValues are the upstream keda values worth setting per cluster.
type ChartValues struct {
	Operator      *Replicas `json:"operator,omitempty"`
	MetricsServer *Replicas `json:"metricsServer,omitempty"`
	Webhooks      *Toggle   `json:"webhooks,omitempty"`
}

// Replicas is a subchart's replica count.
type Replicas struct {
	ReplicaCount *int32 `json:"replicaCount,omitempty"`
}

// Toggle is a subchart's enable flag.
type Toggle struct {
	// Enabled turns the feature on.
	Enabled *bool `json:"enabled,omitempty"`
}

// New returns the keda chart entry, installed into namespace with values.
// The zero Values means "chart defaults".
func New(
	namespace string,
	values Values,
) (cclusternvidiacomv1alpha1.ComponentEntry, error) {
	return catalogs.Entry(Chart, namespace, values)
}

// ScaledObjectCRD is the CustomResourceDefinition of the keda.sh ScaledObject, which
// catalogs/deployments/inference_deployment and dynamo_deployment render.
const ScaledObjectCRD = "scaledobjects.keda.sh"

// APIService is the APIService through which KEDA's metrics server serves the external
// metrics API, external.metrics.k8s.io, that the HorizontalPodAutoscalers KEDA creates
// for ScaledObjects read.
const APIService = "v1beta1.external.metrics.k8s.io"

// OperatorLease is the coordination.k8s.io Lease KEDA's operator holds while it leads.
// The name is a constant in its source (cmd/operator/main.go), whatever the release,
// and the operator creates it in its own namespace. Leader election is off by default in
// the binary, but the chart always starts the operator with --leader-elect.
const OperatorLease = "operator.keda.sh"

// Verify checks that the ScaledObjects the catalog's deployments render can scale: the
// CustomResourceDefinition ScaledObjectCRD exists, so Argo CD can apply them, an operator
// holds OperatorLease and has renewed it lately, so the ScaledObjects become HPAs, and
// the APIService APIService is Available, so those HPAs can read their metrics.
// Available means the server behind the APIService answers. It does not check which
// server that is: another external metrics adapter could back the APIService instead
// of KEDA's metrics server, but in a cluster_base install it would have to replace the
// APIService the chart renders, which Argo CD reports and reverts.
//
// The Lease matters because the metrics server stays Available while the operator is
// down, and then no ScaledObject gets an HPA and metric reads, which the metrics server
// forwards to the operator, fail.
//
// It checks KEDA's APIs and its operator's Lease, not this chart's objects, so a KEDA
// installed by other means passes too, provided its operator runs with leader election.
// It does not check KEDA's admission webhook, which the chart registers with
// failurePolicy Ignore. Nothing here depends on the cluster's domain, so the
// CCLClusterConfig spec is not consulted.
func Verify(ctx context.Context, r client.Reader, _ cclusternvidiacomv1alpha1.CCLClusterConfigSpec) error {
	if err := catalogs.VerifyCRDExists(ctx, r, ScaledObjectCRD); err != nil {
		return err
	}
	if err := catalogs.VerifyLeaseRenewed(ctx, r, OperatorLease); err != nil {
		return err
	}
	return catalogs.VerifyAPIServiceAvailable(ctx, r, APIService)
}
