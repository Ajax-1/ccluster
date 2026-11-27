# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0

"""The ccluster command line.

main is the click group installed as the `ccluster` executable; run without a
subcommand, it prints its usage. init saves the kubeconfig context of the one control
plane the user works with, after checking it serves the ccluster API, to a small config
file; the other commands read it from there. register registers an infra-plane cluster
with that control plane: it creates a cluster-admin ServiceAccount token on the infra
plane, hands it to CCLClient.apply_infraplane on the control plane, and waits for the
control-plane operator to report that it reached the cluster. Both clusters are reached
through kubeconfig contexts, so no credentials are stored by ccluster itself.
unregister reverses register on the control plane and leaves the infra plane alone.
"""

from __future__ import annotations

import base64
import contextlib
import json
import os
import time
from collections.abc import Iterator
from pathlib import Path

import click
import yaml
from kubernetes import client as k8s
from kubernetes import config as k8s_config
from kubernetes.dynamic import DynamicClient
from kubernetes.dynamic.exceptions import ResourceNotFoundError
from urllib3.exceptions import MaxRetryError
from urllib3.util import Url

from ccluster.client import CCLClient
from ccluster.v1alpha1 import API_VERSION, CCLInfraPlane, Kind
from ccluster.v1alpha1.cclinfraplane import Condition, Status


# What register creates on the infra plane. Argo CD deploys charts that install CRDs,
# namespaces and other cluster-scoped objects, so its credentials are cluster-admin, the
# same rights `argocd cluster add` grants its argocd-manager ServiceAccount.
SERVICE_ACCOUNT_NAMESPACE = "kube-system"
SERVICE_ACCOUNT_NAME = "ccluster-manager"
TOKEN_SECRET_NAME = "ccluster-manager-token"
CLUSTER_ROLE_BINDING_NAME = "ccluster-manager"
CLUSTER_ROLE_NAME = "cluster-admin"

# The config file init writes: $CCLUSTER_CONFIG, else ccluster/config.yaml under
# $XDG_CONFIG_HOME or ~/.config.
CONFIG_ENV = "CCLUSTER_CONFIG"

# How long register waits for the token controller to fill in the token Secret.
_TOKEN_TIMEOUT_SECONDS = 30.0
_TOKEN_POLL_SECONDS = 1.0

# How long register waits for the control plane to write the cluster's CCLClusterConfig.
# It is longer than the operator's one-minute retry of a failed write, so register run
# again after a fix, such as installing the ccluster-ip chart, sees that retry.
_CLUSTER_CONFIG_TIMEOUT_SECONDS = 120.0
_CLUSTER_CONFIG_POLL_SECONDS = 2.0
_CLUSTER_CONFIG_APPLIED = "ClusterConfigApplied"


@click.group(
    context_settings={"help_option_names": ["-h", "--help"]},
    invoke_without_command=True,
)
@click.version_option(package_name="ccluster-py")
@click.pass_context
def main(ctx: click.Context) -> None:
    """Manage ccluster infra planes and component sets."""
    if ctx.invoked_subcommand is None:
        click.echo(ctx.get_help())


@main.command()
@click.option(
    "--control-plane",
    "-cp",
    "control_plane",
    required=True,
    help="Kubeconfig context of the control-plane cluster.",
)
def init(control_plane: str) -> None:
    """Set the control plane the other commands work with.

    Checks that the kubeconfig context exists and that its cluster serves the ccluster
    API, then saves the context name to the ccluster config file. Running it again
    replaces the saved control plane. Only the context name is saved; credentials stay in
    the kubeconfig.
    """
    with _kube_errors(control_plane):
        api_client = k8s_config.new_client_from_config(context=control_plane)
        DynamicClient(api_client).resources.get(
            api_version=API_VERSION, kind=Kind.CCL_INFRA_PLANE.value
        )
    path = _save_control_plane(control_plane)
    click.echo(f"Initialized ccluster with control plane {control_plane} (saved to {path})")


@main.command()
@click.argument("name")
@click.option(
    "--namespace",
    "-n",
    required=True,
    help="Control-plane namespace for the CCLInfraPlane and its credentials Secret; "
    "created if it does not exist.",
)
@click.option(
    "--infra-plane",
    "-ip",
    "infra_plane",
    required=True,
    help="Kubeconfig context of the infra-plane cluster to register.",
)
@click.option(
    "--server",
    default=None,
    help="Infra-plane API server URL that Argo CD in the control plane connects to. "
    "Defaults to the infra-plane context's server in the kubeconfig.",
)
def register(
    name: str,
    namespace: str,
    infra_plane: str,
    server: str | None,
) -> None:
    """Register a cluster with the control plane.

    The control plane is the one saved by ccluster init. On the infra plane, creates the
    ServiceAccount kube-system/ccluster-manager, binds it to cluster-admin, and reads its
    long-lived token. On the control plane, applies the Secret NAME-credentials carrying
    that token, the cluster CA and any tls-server-name, and the CCLInfraPlane NAME
    pointing at it. The
    control-plane operator then writes the plane's domain, NAME.NAMESPACE.<its base domain>,
    to the infra plane's CCLClusterConfig, so NAME must be a DNS label. The control plane
    checks the CCLInfraPlane first, so a NAME it refuses creates nothing on the infra plane.
    Re-running reuses the same token.

    register waits for ClusterConfigApplied=True for the submitted credentials, then prints
    the domain. After two minutes it reports the result for those credentials, or says the
    control plane has yet to report on them. The CCLInfraPlane stays, so you can fix the cause
    and run register again.

    Pass --server when the kubeconfig's address is not reachable from the control plane,
    for example a kind cluster, whose kubeconfig points at 127.0.0.1.
    """
    control_plane = _load_control_plane()
    with _kube_errors(control_plane):
        infra_api = k8s_config.new_client_from_config(context=infra_plane)
        control_api = k8s_config.new_client_from_config(context=control_plane)

        # The API server checks the plane, NAME included, before anything is created on
        # the infra plane, so a plane it would refuse leaves no cluster-admin token behind.
        client = CCLClient(namespace, api_client=control_api)
        client.ensure_namespace()
        client.check_infraplane(name=name)

        token, ca_cert = _cluster_admin_token(infra_api)
        server = server or infra_api.configuration.host

        plane, credentials_version = client.apply_infraplane_with_credentials_version(
            name=name,
            server=server,
            bearer_token=token,
            ca_cert=ca_cert,
            server_name=infra_api.configuration.tls_server_name,
        )
        click.echo(
            f"Applied CCLInfraPlane {plane.metadata.namespace}/{plane.metadata.name} "
            f"for {server}; waiting for the control plane to reach the cluster"
        )
        plane = _wait_for_cluster_config(client, name, server, credentials_version)
    click.echo(
        f"Registered CCLInfraPlane {plane.metadata.namespace}/{plane.metadata.name}; "
        f"its domain is {plane.status.domain}"
    )


@main.command()
@click.argument("name")
@click.option(
    "--namespace",
    "-n",
    required=True,
    help="Control-plane namespace of the CCLInfraPlane.",
)
def unregister(name: str, namespace: str) -> None:
    """Unregister a cluster from the control plane.

    Deletes the CCLInfraPlane NAME and then its Secret NAME-credentials from the control
    plane saved by ccluster init; the operator's finalizer removes the copy it made for
    Argo CD. The namespace is left in place, and objects already gone are not an error.

    The infra plane is not touched: its ccluster-manager ServiceAccount and token stay, so
    other registrations of the same cluster keep working and registering it again reuses
    the token.
    """
    control_plane = _load_control_plane()
    with _kube_errors(control_plane):
        control_api = k8s_config.new_client_from_config(context=control_plane)
        CCLClient(namespace, api_client=control_api).delete_infraplane(name=name)
    click.echo(f"Unregistered CCLInfraPlane {namespace}/{name}")


def _config_path() -> Path:
    explicit = os.environ.get(CONFIG_ENV)
    if explicit:
        return Path(explicit)
    base = os.environ.get("XDG_CONFIG_HOME") or Path.home() / ".config"
    return Path(base) / "ccluster" / "config.yaml"


def _load_control_plane() -> str:
    """Return the control plane's kubeconfig context saved by init."""
    path = _config_path()
    try:
        config = yaml.safe_load(path.read_text())
    except FileNotFoundError:
        config = None
    except yaml.YAMLError as e:
        raise click.ClickException(f"Config file {path} is not valid YAML: {e}") from e
    context = None
    if isinstance(config, dict) and isinstance(config.get("controlPlane"), dict):
        context = config["controlPlane"].get("context")
    if not context:
        raise click.ClickException("No control plane is configured; run ccluster init first")
    return context


def _save_control_plane(context: str) -> Path:
    path = _config_path()
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(yaml.safe_dump({"controlPlane": {"context": context}}))
    return path


@contextlib.contextmanager
def _kube_errors(control_plane: str) -> Iterator[None]:
    """Turn Kubernetes configuration, API and connection errors into one-line Click errors.

    A ResourceNotFoundError comes from API discovery on the control plane, which does not
    serve a ccluster kind when the ccluster-cp operator's CRDs are missing.
    """
    try:
        yield
    except ResourceNotFoundError as e:
        raise click.ClickException(
            f"Control plane {control_plane} does not serve the ccluster API; "
            "is the ccluster-cp operator installed?"
        ) from e
    except k8s_config.ConfigException as e:
        raise click.ClickException(f"Kubeconfig could not be loaded: {e}") from e
    except k8s.ApiException as e:
        raise click.ClickException(_api_error(e)) from e
    except MaxRetryError as e:
        message = "Kubernetes API request failed"
        if e.pool is not None:
            host = e.pool.host
            if ":" in host:
                host = f"[{host}]"
            server = Url(scheme=e.pool.scheme, host=host, port=e.pool.port)
            message += f" at {server.url}"
        if e.reason is not None:
            reason = " ".join(str(e.reason).splitlines())
            message += f": {reason}"
        raise click.ClickException(message) from e


def _cluster_admin_token(api_client: k8s.ApiClient) -> tuple[str, bytes]:
    """Create the cluster-admin ServiceAccount and its token Secret; return token and CA.

    Each object that already exists is kept, so a second registration of the same cluster
    returns the same token. The CA is the cluster's, PEM, as the token controller copies
    it into the Secret.
    """
    core = k8s.CoreV1Api(api_client)
    rbac = k8s.RbacAuthorizationV1Api(api_client)

    _create_if_absent(
        core.create_namespaced_service_account,
        SERVICE_ACCOUNT_NAMESPACE,
        k8s.V1ServiceAccount(
            metadata=k8s.V1ObjectMeta(
                name=SERVICE_ACCOUNT_NAME, namespace=SERVICE_ACCOUNT_NAMESPACE
            ),
        ),
    )
    _create_if_absent(
        rbac.create_cluster_role_binding,
        k8s.V1ClusterRoleBinding(
            metadata=k8s.V1ObjectMeta(name=CLUSTER_ROLE_BINDING_NAME),
            role_ref=k8s.V1RoleRef(
                api_group="rbac.authorization.k8s.io",
                kind="ClusterRole",
                name=CLUSTER_ROLE_NAME,
            ),
            subjects=[
                k8s.RbacV1Subject(
                    kind="ServiceAccount",
                    name=SERVICE_ACCOUNT_NAME,
                    namespace=SERVICE_ACCOUNT_NAMESPACE,
                )
            ],
        ),
    )
    # ServiceAccounts no longer get a token Secret of their own, but the token
    # controller still fills in one created with this type and annotation.
    _create_if_absent(
        core.create_namespaced_secret,
        SERVICE_ACCOUNT_NAMESPACE,
        k8s.V1Secret(
            metadata=k8s.V1ObjectMeta(
                name=TOKEN_SECRET_NAME,
                namespace=SERVICE_ACCOUNT_NAMESPACE,
                annotations={"kubernetes.io/service-account.name": SERVICE_ACCOUNT_NAME},
            ),
            type="kubernetes.io/service-account-token",
        ),
    )

    deadline = time.monotonic() + _TOKEN_TIMEOUT_SECONDS
    while True:
        secret = core.read_namespaced_secret(TOKEN_SECRET_NAME, SERVICE_ACCOUNT_NAMESPACE)
        data = secret.data or {}
        if data.get("token") and data.get("ca.crt"):
            return (
                base64.b64decode(data["token"]).decode(),
                base64.b64decode(data["ca.crt"]),
            )
        if time.monotonic() >= deadline:
            raise click.ClickException(
                f"Secret {SERVICE_ACCOUNT_NAMESPACE}/{TOKEN_SECRET_NAME} was not given a "
                f"token within {_TOKEN_TIMEOUT_SECONDS:g}s"
            )
        time.sleep(_TOKEN_POLL_SECONDS)


def _wait_for_cluster_config(
    client: CCLClient, name: str, server: str, credentials_version: str
) -> CCLInfraPlane:
    """Wait for ClusterConfigApplied=True for the submitted credentials version."""
    deadline = time.monotonic() + _CLUSTER_CONFIG_TIMEOUT_SECONDS
    while True:
        plane = client.get_infraplane(name=name)
        conditions = plane.status.conditions if plane.status else None
        condition = next((c for c in conditions or [] if c.type == _CLUSTER_CONFIG_APPLIED), None)
        current = (
            plane.status is not None
            and plane.status.observed_credentials_resource_version == credentials_version
        )
        if current and condition is not None and condition.status == Status.true:
            return plane
        if time.monotonic() >= deadline:
            raise click.ClickException(_cluster_config_error(plane, condition, server, current))
        time.sleep(_CLUSTER_CONFIG_POLL_SECONDS)


def _cluster_config_error(
    plane: CCLInfraPlane, condition: Condition | None, server: str, current: bool
) -> str:
    """Report the cause of a registration timeout from the latest plane status."""
    prefix = (
        f"CCLInfraPlane {plane.metadata.namespace}/{plane.metadata.name} is applied, "
        f"but after {_CLUSTER_CONFIG_TIMEOUT_SECONDS:g}s"
    )
    if not current and plane.status is not None:
        available = next((c for c in plane.status.conditions or [] if c.type == "Available"), None)
        if available is not None and available.status == Status.false:
            return f"{prefix} Available is False ({available.reason}): {available.message}"

    if condition is None:
        detail = (
            f"it has no {_CLUSTER_CONFIG_APPLIED} condition; "
            "is the ccluster-cp operator running?"
        )
    elif not current:
        detail = (
            f"the control plane has not reported {_CLUSTER_CONFIG_APPLIED} "
            "for the submitted credentials."
        )
    else:
        return (
            f"{prefix} {_CLUSTER_CONFIG_APPLIED} is {condition.status.value} ({condition.reason}): "
            f"{condition.message}; if the control plane cannot reach {server}, run register "
            "again with --server set to an address it can reach"
        )

    if not current:
        detail += (
            " An older control-plane operator or CCLInfraPlane CRD may omit the credentials version, "
            "or another write may have superseded the credentials Secret."
        )
    return f"{prefix} {detail}"


def _create_if_absent(create, *args) -> None:
    """Call a typed client's create method, treating AlreadyExists as success."""
    try:
        create(*args)
    except k8s.ApiException as e:
        if e.status != 409:
            raise


def _api_error(e: k8s.ApiException) -> str:
    """A one-line description of a failed API request, with the server's message if any."""
    message = e.reason
    try:
        message = json.loads(e.body)["message"]
    except (TypeError, ValueError, KeyError):
        pass
    return f"API request failed ({e.status}): {message}"
