#!/usr/bin/env python3
"""Verify a Helm chart against the kovko.top deployment conventions.

Renders the chart with ingress.httpOnly=true, ingress.httpOnly=false, a shared TLS
secret and ingress disabled, and checks routing, TLS, redirect, WebEndpoint, Service
wiring and env values. Pass the same -f/--set arguments you deploy with so `required`
values (secrets, WebEndpoint name) resolve. Exit code 1 means at least one check failed.

Example:
  verify_chart.py ./helm/my-app -f kovkotop-values.yaml
  verify_chart.py ./helm/my-api --api --set secretEnv.TOKEN=dummy
"""

import argparse
import base64
import os
import pathlib
import re
import shutil
import subprocess
import sys

import yaml

SKILL_DIR = pathlib.Path(__file__).resolve().parent.parent
RELEASE_NAME = "verify"
SHARED_TLS_SECRET = "verify-shared-tls"
WEBENDPOINT_API_VERSION = "apps.kovko.top/v1alpha1"
WORKLOAD_KINDS = ("Deployment", "StatefulSet", "DaemonSet", "Job", "CronJob")
HOST_PATTERN = re.compile(r"Host\(`([^`]+)`\)")
LOCAL_SCHEMA_LOCATION = str(SKILL_DIR / "assets" / "schemas" / "{{.Group}}" / "{{.ResourceKind}}_{{.ResourceAPIVersion}}.json")
CRD_SCHEMA_CATALOG = (
    "https://raw.githubusercontent.com/datreeio/CRDs-catalog/main/"
    "{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json"
)

SCENARIOS = {
    "http-only": ["ingress.enabled=true", "ingress.httpOnly=true"],
    "https": ["ingress.enabled=true", "ingress.httpOnly=false"],
    "https-shared-secret": ["ingress.enabled=true", "ingress.httpOnly=false", f"ingress.tls.secretName={SHARED_TLS_SECRET}"],
    "ingress-disabled": ["ingress.enabled=false"],
}


class Report:
    def __init__(self):
        self.failures = []
        self.warnings = []
        self.passed = 0

    def check(self, scenario, condition, message):
        if condition:
            self.passed += 1
        else:
            self.failures.append(f"FAIL [{scenario}] {message}")
        return condition

    def warn(self, scenario, message):
        self.warnings.append(f"WARN [{scenario}] {message}")


def of_kind(documents, kind):
    return [document for document in documents if document.get("kind") == kind]


def name_of(document):
    return document.get("metadata", {}).get("name", "")


def pod_spec_of(workload):
    if workload["kind"] == "CronJob":
        return workload["spec"]["jobTemplate"]["spec"]["template"]["spec"]
    return workload["spec"]["template"]["spec"]


def pod_labels_of(workload):
    if workload["kind"] == "CronJob":
        return workload["spec"]["jobTemplate"]["spec"]["template"]["metadata"].get("labels", {})
    return workload["spec"]["template"]["metadata"].get("labels", {})


def routes_of(ingress_route):
    return ingress_route.get("spec", {}).get("routes", [])


def run_helm(helm_binary, command, chart_dir, helm_arguments, scenario_sets):
    arguments = [helm_binary, command]
    if command == "template":
        arguments.append(RELEASE_NAME)
    arguments.append(chart_dir)
    arguments.extend(helm_arguments)
    for assignment in scenario_sets:
        arguments.extend(["--set", assignment])
    return subprocess.run(arguments, capture_output=True, text=True)


def check_http_only(report, scenario, documents):
    ingress_routes = of_kind(documents, "IngressRoute")
    report.check(scenario, len(ingress_routes) == 1, f"expected exactly 1 IngressRoute, found {len(ingress_routes)}")
    report.check(scenario, not of_kind(documents, "Certificate"), "no Certificate may be rendered in HTTP-only mode")
    redirect_middlewares = [m for m in of_kind(documents, "Middleware") if "redirectScheme" in m.get("spec", {})]
    report.check(scenario, not redirect_middlewares, "no redirectScheme Middleware may be rendered in HTTP-only mode")
    for ingress_route in ingress_routes:
        report.check(scenario, "tls" not in ingress_route["spec"], f"IngressRoute {name_of(ingress_route)} must not use TLS")
        for route in routes_of(ingress_route):
            middleware_names = [middleware.get("name") for middleware in route.get("middlewares", []) or []]
            report.check(scenario, not any("redirect" in str(name) for name in middleware_names),
                         f"IngressRoute {name_of(ingress_route)} must not redirect in HTTP-only mode")


def check_https(report, scenario, documents, service_name, expected_secret_name=None):
    ingress_routes = of_kind(documents, "IngressRoute")
    if not report.check(scenario, len(ingress_routes) == 2, f"expected 2 IngressRoutes (HTTPS + HTTP redirect), found {len(ingress_routes)}"):
        return
    secure_routes = [route for route in ingress_routes if route["spec"].get("tls")]
    plain_routes = [route for route in ingress_routes if not route["spec"].get("tls")]
    if not report.check(scenario, len(secure_routes) == 1 and len(plain_routes) == 1,
                        "expected one IngressRoute with tls and one without"):
        return
    secure_route, plain_route = secure_routes[0], plain_routes[0]

    middlewares = {name_of(m): m for m in of_kind(documents, "Middleware")}
    for middleware_name in middlewares:
        report.check(scenario, middleware_name.startswith(service_name),
                     f"Middleware {middleware_name} must be release-scoped (prefix {service_name})")

    for route in routes_of(plain_route):
        redirect_found = False
        for reference in route.get("middlewares", []) or []:
            spec = middlewares.get(reference.get("name"), {}).get("spec", {})
            redirect = spec.get("redirectScheme", {})
            redirect_found = redirect_found or (redirect.get("scheme") == "https" and redirect.get("permanent") is True)
        report.check(scenario, redirect_found,
                     f"HTTP IngressRoute {name_of(plain_route)} must use a redirectScheme https permanent Middleware")
    for route in routes_of(secure_route):
        references = [reference.get("name") for reference in route.get("middlewares", []) or []]
        report.check(scenario, not any("redirectScheme" in middlewares.get(name, {}).get("spec", {}) for name in references),
                     f"HTTPS IngressRoute {name_of(secure_route)} must not redirect")

    report.check(scenario, not set(secure_route["spec"]["entryPoints"]) & set(plain_route["spec"]["entryPoints"]),
                 "HTTP and HTTPS IngressRoutes must use different entry points")
    secure_matches = sorted(route["match"] for route in routes_of(secure_route))
    plain_matches = sorted(route["match"] for route in routes_of(plain_route))
    report.check(scenario, secure_matches == plain_matches,
                 f"HTTP and HTTPS routes must share the same match rules: {plain_matches} vs {secure_matches}")

    tls_secret_name = secure_route["spec"]["tls"].get("secretName")
    report.check(scenario, bool(tls_secret_name), "HTTPS IngressRoute must reference tls.secretName (cert-manager), not certResolver")
    certificates = of_kind(documents, "Certificate")
    if expected_secret_name:
        report.check(scenario, not certificates, "no Certificate may be rendered when ingress.tls.secretName is set")
        report.check(scenario, tls_secret_name == expected_secret_name,
                     f"HTTPS IngressRoute must use ingress.tls.secretName ({expected_secret_name}), found {tls_secret_name}")
        return
    if not report.check(scenario, len(certificates) == 1, f"expected exactly 1 Certificate, found {len(certificates)}"):
        return
    certificate = certificates[0]["spec"]
    report.check(scenario, certificate.get("secretName") == tls_secret_name,
                 f"Certificate secretName {certificate.get('secretName')} must match IngressRoute tls.secretName {tls_secret_name}")
    report.check(scenario, bool(certificate.get("issuerRef", {}).get("name")), "Certificate must reference an issuer")
    route_hosts = {host for match in secure_matches for host in HOST_PATTERN.findall(match)}
    report.check(scenario, route_hosts <= set(certificate.get("dnsNames", [])),
                 f"Certificate dnsNames {certificate.get('dnsNames')} must cover route hosts {sorted(route_hosts)}")


def check_routes_target_service(report, scenario, documents, service, is_api):
    service_port = service["spec"]["ports"][0]["port"]
    for ingress_route in of_kind(documents, "IngressRoute"):
        for route in routes_of(ingress_route):
            if is_api:
                report.check(scenario, "PathPrefix(" in route["match"],
                             f"backend API route {name_of(ingress_route)} must be limited with PathPrefix, found {route['match']}")
            for target in route.get("services", []):
                report.check(scenario, target.get("name") == name_of(service) and target.get("port") == service_port,
                             f"IngressRoute {name_of(ingress_route)} must target Service {name_of(service)}:{service_port}, "
                             f"found {target.get('name')}:{target.get('port')}")


def check_web_endpoint(report, scenario, documents, is_api):
    web_endpoints = of_kind(documents, "WebEndpoint")
    if is_api:
        report.check(scenario, not web_endpoints, "backend APIs must not render a WebEndpoint")
        return
    if not report.check(scenario, len(web_endpoints) == 1,
                        f"user-facing apps must render exactly 1 WebEndpoint, found {len(web_endpoints)}"):
        return
    web_endpoint = web_endpoints[0]
    report.check(scenario, web_endpoint.get("apiVersion") == WEBENDPOINT_API_VERSION,
                 f"WebEndpoint apiVersion must be {WEBENDPOINT_API_VERSION}")
    spec = web_endpoint.get("spec", {})
    for field in ("name", "description", "url", "icon"):
        value = spec.get(field)
        report.check(scenario, isinstance(value, str) and value.strip() == value and value != "",
                     f"WebEndpoint spec.{field} must be a non-empty string without surrounding whitespace, found {value!r}")
    for field in ("url", "icon"):
        report.check(scenario, str(spec.get(field, "")).startswith(("https://", "http://")),
                     f"WebEndpoint spec.{field} must be an absolute http(s) URL (the launcher renders icon as <img src>)")
    route_hosts = {host for route in of_kind(documents, "IngressRoute") for r in routes_of(route) for host in HOST_PATTERN.findall(r["match"])}
    url_host = re.sub(r"^https?://", "", str(spec.get("url", ""))).split("/")[0]
    if route_hosts and url_host not in route_hosts:
        report.warn(scenario, f"WebEndpoint url host {url_host} differs from the routed hosts {sorted(route_hosts)}")


def check_workloads(report, scenario, documents, service):
    workloads = [document for document in documents if document.get("kind") in WORKLOAD_KINDS]
    selector = service["spec"].get("selector", {})
    selected = [w for w in workloads if w["kind"] != "CronJob" and selector.items() <= pod_labels_of(w).items()]
    report.check(scenario, len(selected) == 1,
                 f"Service {name_of(service)} selector {selector} must select exactly one workload, selects {[name_of(w) for w in selected]}")
    target_port = service["spec"]["ports"][0].get("targetPort")
    for workload in selected:
        ports = [port for container in pod_spec_of(workload)["containers"] for port in container.get("ports", [])]
        report.check(scenario, any(port.get("name") == target_port or port.get("containerPort") == target_port for port in ports),
                     f"Service targetPort {target_port} must exist on {workload['kind']} {name_of(workload)}")
    for workload in workloads:
        pod_spec = pod_spec_of(workload)
        for container in pod_spec.get("initContainers", []) + pod_spec.get("containers", []):
            for variable in container.get("env", []) or []:
                value = variable.get("value")
                report.check(scenario, not isinstance(value, str) or value == value.strip(),
                             f"{workload['kind']} {name_of(workload)} container {container['name']} env {variable['name']} "
                             f"has surrounding whitespace: {value!r}")
    for config_map in of_kind(documents, "ConfigMap"):
        for key, value in (config_map.get("data") or {}).items():
            report.check(scenario, not isinstance(value, str) or value == value.strip(),
                         f"ConfigMap {name_of(config_map)} key {key} has surrounding whitespace: {value!r}")
    for secret in of_kind(documents, "Secret"):
        string_data = secret.get("stringData") or {}
        decoded_data = {key: base64.b64decode(value or "").decode("utf-8", "replace")
                        for key, value in (secret.get("data") or {}).items()}
        for key, value in {**decoded_data, **string_data}.items():
            report.check(scenario, not isinstance(value, str) or value == value.strip(),
                         f"Secret {name_of(secret)} key {key} has surrounding whitespace (value not shown)")


def run_kubeconform(report, scenario, kubeconform_binary, manifest):
    result = subprocess.run(
        [kubeconform_binary, "-strict", "-summary", "-ignore-missing-schemas",
         "-schema-location", "default", "-schema-location", LOCAL_SCHEMA_LOCATION,
         "-schema-location", CRD_SCHEMA_CATALOG, "-"],
        input=manifest, capture_output=True, text=True,
    )
    report.check(scenario, result.returncode == 0, f"kubeconform failed:\n{result.stdout}{result.stderr}")


def parse_arguments():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("chart_dir", help="path to the chart directory")
    parser.add_argument("--api", action="store_true", help="chart is a backend API (must not have a WebEndpoint)")
    parser.add_argument("-f", "--values", action="append", default=[], help="values file (repeatable)")
    parser.add_argument("--set", action="append", default=[], dest="sets", help="helm --set value (repeatable)")
    parser.add_argument("--helm", default=os.environ.get("HELM", "helm"), help="helm binary (default $HELM or helm)")
    parser.add_argument("--kubeconform", default=os.environ.get("KUBECONFORM", "kubeconform"),
                        help="kubeconform binary for schema validation; skipped when not found")
    return parser.parse_args()


def main():
    arguments = parse_arguments()
    helm_binary = shutil.which(arguments.helm)
    if not helm_binary:
        sys.exit(f"helm not found ({arguments.helm}); install it or pass --helm / set HELM")
    kubeconform_binary = shutil.which(arguments.kubeconform)
    helm_arguments = [item for path in arguments.values for item in ("-f", path)]
    helm_arguments += [item for assignment in arguments.sets for item in ("--set", assignment)]

    report = Report()
    for scenario, scenario_sets in SCENARIOS.items():
        lint = run_helm(helm_binary, "lint", arguments.chart_dir, helm_arguments, scenario_sets)
        report.check(scenario, lint.returncode == 0, f"helm lint failed:\n{lint.stdout}{lint.stderr}")
        rendered = run_helm(helm_binary, "template", arguments.chart_dir, helm_arguments, scenario_sets)
        if not report.check(scenario, rendered.returncode == 0, f"helm template failed:\n{rendered.stderr}"):
            continue
        documents = [document for document in yaml.safe_load_all(rendered.stdout) if document]

        services = {name_of(service): service for service in of_kind(documents, "Service")}
        deployments = of_kind(documents, "Deployment")
        if not report.check(scenario, len(deployments) == 1, f"expected exactly 1 Deployment, found {len(deployments)}"):
            continue
        app_service = services.get(name_of(deployments[0]))
        if not report.check(scenario, app_service is not None, f"expected a Service named like the Deployment ({name_of(deployments[0])})"):
            continue

        if scenario == "http-only":
            check_http_only(report, scenario, documents)
        elif scenario == "https":
            check_https(report, scenario, documents, name_of(app_service))
        elif scenario == "https-shared-secret":
            check_https(report, scenario, documents, name_of(app_service), expected_secret_name=SHARED_TLS_SECRET)
        else:
            for kind in ("IngressRoute", "Middleware", "Certificate"):
                report.check(scenario, not of_kind(documents, kind), f"no {kind} may be rendered when ingress.enabled=false")
        check_routes_target_service(report, scenario, documents, app_service, arguments.api)
        check_web_endpoint(report, scenario, documents, arguments.api)
        check_workloads(report, scenario, documents, app_service)
        if kubeconform_binary:
            run_kubeconform(report, scenario, kubeconform_binary, rendered.stdout)

    if not kubeconform_binary:
        report.warn("all", "kubeconform not found; skipped schema validation")
    for line in report.warnings + report.failures:
        print(line)
    print(f"{report.passed} checks passed, {len(report.failures)} failed, {len(report.warnings)} warnings")
    sys.exit(1 if report.failures else 0)


if __name__ == "__main__":
    main()
