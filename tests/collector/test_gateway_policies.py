import pytest
from helpers import RELEASE_NAMESPACE, render_chart

TRUSTED = {"control-plane": "192.0.2.0/24", "worker": "198.51.100.0/24"}
GATEWAYS = {"control-plane": "loco-control-plane", "worker": "eg"}
LISTENERS = {
    "control-plane": [("TCP", 10443)],
    "worker": [("TCP", 10080), ("TCP", 10443)],
}


def selects(policy, labels):
    selector = policy["spec"]["podSelector"]
    expressions = selector.get("matchExpressions", [])
    assert {expression["operator"] for expression in expressions} <= {"DoesNotExist"}
    return all(
        labels.get(key) == value
        for key, value in selector.get("matchLabels", {}).items()
    ) and not any(expression["key"] in labels for expression in expressions)


def admitted(policies, gateway):
    """The ports the policies admit to a gateway's proxies, each with the ranges it is open to."""
    labels = {
        "app.kubernetes.io/component": "proxy",
        "app.kubernetes.io/managed-by": "envoy-gateway",
        "gateway.envoyproxy.io/owning-gateway-name": gateway,
        "gateway.envoyproxy.io/owning-gateway-namespace": RELEASE_NAMESPACE,
    }
    selected = [policy for policy in policies if selects(policy, labels)]
    assert selected, f"no policy covers the proxies of {gateway}"
    ports = {}
    for policy in selected:
        for rule in policy["spec"].get("ingress", []):
            sources = {
                source["ipBlock"]["cidr"] if source else "any"
                for source in rule.get("from", [None])
            }
            for port in rule["ports"]:
                ports.setdefault((port["protocol"], port["port"]), set()).update(
                    sources
                )
    return ports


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
        sources = {TRUSTED[name]} if mode else {"any"}
        assert admitted(policies, GATEWAYS[name]) == dict.fromkeys(
            LISTENERS[name], sources
        )
