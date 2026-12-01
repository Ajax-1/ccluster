/*
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: Apache-2.0
*/

package deployments

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestScaleUpCountsEachPodOnce pins inference_deployment's scale-up query. Two jobs
// scrape each sidecar, the chart's ServiceMonitor and the cluster's envoy-stats
// PodMonitor, so a plain sum counts every request in flight twice and the deployment
// scales out at half its hpa.averageValue.
func TestScaleUpCountsEachPodOnce(t *testing.T) {
	const want = `sum(max by (pod) (envoy_http_downstream_rq_active{
		namespace="ccluster-ci",
		deployment_id="ci-inference",
		http_conn_manager_prefix="inbound_0.0.0.0_8000"
	})) or on() vector(0)`
	objects := renderChart(t, helmBinary(t), "inference_deployment",
		filepath.Join("inference_deployment", "ci", "default-values.yaml"))
	var got string
	for _, obj := range objects {
		visit(obj, func(_ string, value any) {
			if trigger, ok := value.(map[string]any); ok && trigger["metricName"] == "ci-inference-envoy-rq-active" {
				got, _ = trigger["query"].(string)
			}
		})
	}
	if got == "" {
		t.Fatal("no KEDA trigger ci-inference-envoy-rq-active with a query")
	}
	// PromQL ignores whitespace between tokens; compare without it.
	squash := func(s string) string { return strings.Join(strings.Fields(s), "") }
	if squash(got) != squash(want) {
		t.Errorf("scale-up query = %s, want %s", got, want)
	}
}
