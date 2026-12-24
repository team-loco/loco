import pytest
from helpers import RELEASE_NAMESPACE, render_chart

TRUSTED = {"control-plane": "192.0.2.0/24", "worker": "198.51.100.0/24"}
GATEWAYS = {"control-plane": "loco-control-plane", "worker": "eg"}


def selects(policy, labels):
    selector = policy["spec"]["podSelector"]
    expressions = selector.get("matchExpressions", [])
    assert {expression["operator"] for expression in expressions} <= {"DoesNotExist"}
    return all(
        labels.get(key) == value
        for key, value in selector.get("matchLabels", {}).items()
    ) and not any(expression["key"] in labels for expression in expressions)


def admitted(policies, gateway):
    """The address ranges the policies admit to the HTTPS port of a gateway's proxies."""
    labels = {
        "app.kubernetes.io/component": "proxy",
        "app.kubernetes.io/managed-by": "envoy-gateway",
        "gateway.envoyproxy.io/owning-gateway-name": gateway,
        "gateway.envoyproxy.io/owning-gateway-namespace": RELEASE_NAMESPACE,
    }
    selected = [policy for policy in policies if selects(policy, labels)]
    if not selected:
        return {"any"}
    return {
        source["ipBlock"]["cidr"] if source else "any"
        for policy in selected
        for rule in policy["spec"].get("ingress", [])
        if {"protocol": "TCP", "port": 10443} in rule["ports"]
        for source in rule.get("from", [None])
    }


@pytest.mark.parametrize("control_plane", ["", "required"])
@pytest.mark.parametrize("worker", ["", "required"])
def test_each_gateway_admits_its_own_load_balancer(control_plane, worker):
    modes = {"control-plane": control_plane, "worker": worker}
    settings = {
        name: {"proxyProtocol": {"mode": mode, "trustedCIDRs": [TRUSTED[name]]}}
        for name, mode in modes.items()
    }
    documents = render_chart(
        "loco-control-plane",
        {
            "gatewayNamespace": RELEASE_NAMESPACE,
            "gateway": settings["control-plane"],
        },
    ) + render_chart("loco-worker", {"envoyProxy": settings["worker"]})
    policies = [
        document
        for document in documents
        if document["kind"] == "NetworkPolicy"
        and document["metadata"]["namespace"] == RELEASE_NAMESPACE
    ]
    for name, mode in modes.items():
        want = {TRUSTED[name]} if mode else {"any"}
        assert admitted(policies, GATEWAYS[name]) == want
