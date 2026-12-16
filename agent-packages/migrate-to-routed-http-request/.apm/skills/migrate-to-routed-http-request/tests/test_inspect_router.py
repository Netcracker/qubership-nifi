import json
import math
import sys
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import ANY, Mock, call

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import inspect_router

URL = "https://nifi.example.org"
SERVICES = URL + "/nifi-api/flow/process-groups/root/controller-services?includeDescendantGroups=false"
PROCESSORS = URL + "/nifi-api/flow/processor-types"
ROUTER = {
    "name": "DefaultStandardHttpRouterService",
    "type": "org.qubership.nifi.service.http.StandardHttpRouterService",
    "id": "6b823278-539c-499c-a0d3-2a426a8e5008",
    "state": "ENABLED",
    "properties": {"listening-port": "8081"},
}
BUNDLE = {"artifact": "qubership-nifi-http-router-processors-nar", "version": "2.10.0"}
PROCESSOR = {"type": "org.qubership.nifi.processors.http.HandleRoutedHttpRequest", "bundle": BUNDLE}


def response(body, status=200):
    result = Mock(status_code=status)
    result.json.return_value = body
    return result


@pytest.fixture
def client(monkeypatch):
    get = Mock()
    monkeypatch.setitem(sys.modules, "requests_pkcs12", SimpleNamespace(get=get))
    monkeypatch.setattr(sys, "argv", ["inspect_router.py", URL, "--client-cert", "operator.pfx"])
    return get


@pytest.mark.parametrize("source", ["file", "environment", "unencrypted"])
def test_reads_root_router_and_installed_bundle(client, source, tmp_path, monkeypatch, capsys):
    password = None
    verify = True
    if source == "file":
        secret = tmp_path / "operator.pass"
        secret.write_bytes(b"test password\r\n")
        sys.argv.extend(["--password-file", str(secret), "--ca-cert", "internal.pem"])
        password = b"test password"
        verify = "internal.pem"
    elif source == "environment":
        monkeypatch.setenv("CERT_SECRET", "test password")
        sys.argv.extend(["--password-env", "CERT_SECRET"])
        password = b"test password"
    client.side_effect = [
        response({"controllerServices": [{"component": {"name": "Unrelated"}}, {"component": ROUTER}]}),
        response({"processorTypes": [{"type": "unrelated"}, PROCESSOR]}),
    ]

    inspect_router.main()

    options = {
        "pkcs12_filename": "operator.pfx",
        "pkcs12_password": password,
        "verify": verify,
        "timeout": ANY,
        "allow_redirects": False,
    }
    assert client.call_args_list == [call(SERVICES, **options), call(PROCESSORS, **options)]
    for invocation in client.call_args_list:
        timeout = invocation.kwargs["timeout"]
        assert 0 < timeout < math.inf
    assert json.loads(capsys.readouterr().out) == {
        "name": "DefaultStandardHttpRouterService", "instanceId": ROUTER["id"],
        "versionedComponentId": None, "state": "ENABLED", "listener": {"listening-port": "8081"},
        "processorBundles": [BUNDLE],
    }


@pytest.mark.parametrize("args,message", [
    pytest.param([URL], "--client-cert", id="missing-client-certificate"),
    pytest.param([URL, "--client-cert", "client.pfx", "--password-env", "MISSING_SECRET"],
                 "MISSING_SECRET is unset", id="unset-password-variable"),
    pytest.param([URL, "--client-cert", "client.pfx", "--password-env", "SECRET", "--password-file", "secret"],
                 "not allowed with argument", id="conflicting-password-sources"),
    pytest.param(["http://nifi.example.org", "--client-cert", "client.pfx"], "HTTPS", id="plaintext-url"),
])
def test_invalid_arguments_stop_before_connecting(client, args, message, monkeypatch, capsys):
    monkeypatch.delenv("MISSING_SECRET", raising=False)
    sys.argv[1:] = args
    with pytest.raises(SystemExit) as error:
        inspect_router.main()
    assert error.value.code == 2
    assert message in capsys.readouterr().err
    client.assert_not_called()


@pytest.mark.parametrize("routers", [
    pytest.param([], id="missing"),
    pytest.param([dict(ROUTER, type="OtherService")], id="wrong-type"),
    pytest.param([ROUTER, dict(ROUTER, id="other")], id="duplicate-name"),
])
def test_requires_one_named_root_router(client, routers):
    client.return_value = response({"controllerServices": [{"component": router} for router in routers]})
    with pytest.raises(SystemExit, match="Expected one root .*DefaultStandardHttpRouterService"):
        inspect_router.main()
    assert client.call_count == 1


def test_missing_processor_bundle_stops_inspection(client):
    client.side_effect = [
        response({"controllerServices": [{"component": ROUTER}]}),
        response({"processorTypes": [{"type": "unrelated"}]}),
    ]
    with pytest.raises(SystemExit, match="Missing .*HandleRoutedHttpRequest"):
        inspect_router.main()


def test_redirect_stops_before_reading_the_response_body(client):
    redirect = response({}, status=302)
    client.return_value = redirect
    with pytest.raises(SystemExit, match="Unexpected NiFi response .*302"):
        inspect_router.main()
    redirect.json.assert_not_called()


def test_http_error_propagates_before_reading_the_response_body(client):
    denied = response({}, status=403)
    denied.raise_for_status.side_effect = PermissionError("403 Forbidden")
    client.return_value = denied
    with pytest.raises(PermissionError, match="403 Forbidden"):
        inspect_router.main()
    denied.json.assert_not_called()
