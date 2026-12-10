"""Validate actual enrolled identities; never log tokens or secret values."""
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
custody = pathlib.Path(sys.argv[1])
public_context = ssl.create_default_context(cafile=sys.argv[2])
public_origin = "https://bao.localhost"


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
        credential = json.loads((custody / (project + "-writer.json")).read_text())
        assert credential["project"] == project and credential["address"] == public_origin
        pair = {key: credential[key] for key in ("role_id", "secret_id")}
        assert (custody / (project + "-writer.json")).stat().st_mode & 0o777 == 0o600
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
