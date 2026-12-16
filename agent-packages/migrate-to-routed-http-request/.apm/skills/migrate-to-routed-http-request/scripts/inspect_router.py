"""Read the root router and installed processor versions using NiFi mutual TLS."""

import argparse
import json
import os
from pathlib import Path
from urllib.parse import urlsplit

from migrate import ROUTER, ROUTER_TYPE, TARGET


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("url", help="NiFi HTTPS base URL without /nifi-api")
    parser.add_argument("--client-cert", required=True, type=Path, help="PKCS#12 client certificate and key")
    parser.add_argument("--ca-cert", type=Path, help="PEM CA bundle, defaults to the Requests trust store")
    source = parser.add_mutually_exclusive_group()
    source.add_argument("--password-file", type=Path, help="File containing the PKCS#12 password")
    source.add_argument("--password-env", help="Name of the environment variable holding the PKCS#12 password")
    args = parser.parse_args()
    if urlsplit(args.url).scheme != "https":
        parser.error("Use an HTTPS URL")

    password = None
    if args.password_file:
        password = args.password_file.read_bytes().rstrip(b"\r\n")
    elif args.password_env:
        if args.password_env not in os.environ:
            parser.error(f"Environment variable {args.password_env} is unset")
        password = os.environ[args.password_env].encode("utf-8")

    import requests_pkcs12

    def get(path):
        response = requests_pkcs12.get(
            args.url.rstrip("/") + "/nifi-api/" + path,
            pkcs12_filename=str(args.client_cert),
            pkcs12_password=password,
            verify=str(args.ca_cert) if args.ca_cert else True,
            timeout=20,
            allow_redirects=False,
        )
        response.raise_for_status()
        if response.status_code != 200:
            raise SystemExit(f"Unexpected NiFi response ({response.status_code})")
        return response.json()

    services = get("flow/process-groups/root/controller-services?includeDescendantGroups=false")
    routers = [s["component"] for s in services["controllerServices"] if s["component"]["name"] == ROUTER]
    if len(routers) != 1 or routers[0]["type"] != ROUTER_TYPE:
        raise SystemExit(f"Expected one root {ROUTER_TYPE} named {ROUTER}")
    router = routers[0]
    bundles = [p["bundle"] for p in get("flow/processor-types")["processorTypes"] if p["type"] == TARGET]
    if not bundles:
        raise SystemExit(f"Missing {TARGET}")
    print(json.dumps({
        "name": ROUTER,
        "instanceId": router["id"],
        "versionedComponentId": router.get("versionedComponentId"),
        "state": router["state"],
        "listener": router["properties"],
        "processorBundles": bundles,
    }, indent=2))


if __name__ == "__main__":
    main()
