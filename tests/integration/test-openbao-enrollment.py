"""Validate actual enrolled identities; never log tokens or secret values."""
import base64
import json
import pathlib
import secrets
import ssl
import sys
import urllib.error
import urllib.request

base = pathlib.Path("/etc/bluegreen/openbao")
context = ssl.create_default_context(cafile=str(base / "first" / "ca.pem"))
origin = "https://127.0.0.1:8200"
public_context = ssl.create_default_context(cafile=sys.argv[1])
codes = dict(zip(("first", "second"), sys.stdin.read().splitlines()))
public_origin = "https://bao.localhost:" + sys.argv[2]


def request(path, body=None, token=None, public=False):
    data = None if body is None else json.dumps(body).encode()
    headers = {"X-Vault-Request": "true", "Content-Type": "application/json"}
    if token:
        headers["X-Vault-Token"] = token
    req = urllib.request.Request((public_origin if public else origin) + "/v1/" + path, data=data, headers=headers)
    try:
        with urllib.request.urlopen(req, context=public_context if public else context, timeout=10) as response:
            raw = response.read()
            return response.status, json.loads(raw) if raw else {}
    except urllib.error.HTTPError as error:
        return error.code, {}


def login(project, writer=False):
    if writer:
        code = codes[project]
        assert code.startswith("bg1.")
        encoded = code[4:]
        connection = json.loads(base64.urlsafe_b64decode(encoded + "=" * (-len(encoded) % 4)))
        assert connection["p"] == project and connection["a"] == public_origin
        status, response = request("sys/wrapping/lookup", {}, connection["t"], public=True)
        assert status == 200 and response["data"]["creation_path"] == "auth/approle/role/bluegreen-" + project + "-writer/secret-id"
        status, response = request("sys/wrapping/unwrap", {}, connection["t"], public=True)
        assert status == 200
        pair = {"role_id": connection["r"], "secret_id": response["data"]["secret_id"]}
        assert request("sys/wrapping/unwrap", {}, connection["t"], public=True)[0] != 200, "invitation replay accepted"
        assert not (base / project / "writer_secret_id").exists(), "writer identity leaked to runtime"
    else:
        directory = base / project
        pair = {key: (directory / key).read_text() for key in ("role_id", "secret_id")}
    status, payload = request("auth/approle/login", pair, public=writer)
    assert status == 200, "AppRole authentication failed"
    return payload["auth"]["client_token"]


writer = login("first", True)
reader = login("first")
other = login("second", True)
assert request("sys/health", public=True)[0] == 404, "public admin route exposed"
assert request("sys/mounts", token=writer, public=True)[0] == 404, "public mount API exposed"
assert request("sys/wrapping/wrap", {}, writer, public=True)[0] == 404, "public invitation issuance exposed"
path = "kv/data/projects/first/env/backend"
value = secrets.token_hex(16)
body = {"data": {"TOKEN": value}, "options": {"cas": 0}}
assert request(path, body, writer, public=True)[0] in (200, 204), "writer failed"
status, response = request(path, token=reader)
assert status == 200 and response["data"]["data"]["TOKEN"] == value, "reader failed"
assert request(path, body, reader)[0] == 403, "reader could write"
assert request(path, token=other, public=True)[0] == 403, "cross-project read allowed"
assert request("kv/data/projects/second/env/backend", body, writer, public=True)[0] == 403, "cross-project write allowed"
assert request("kv/data/projects/first/other", body, writer, public=True)[0] == 404, "writer scope too broad"
assert request("auth/token/revoke-self", {}, writer, public=True)[0] in (200, 204)
assert request("auth/token/revoke-self", {}, other, public=True)[0] in (200, 204)
print("Real OpenBao project AppRole isolation and scoped write passed.")
