"""Validate actual enrolled identities; never log tokens or secret values."""
import json
import pathlib
import secrets
import ssl
import urllib.error
import urllib.request

base = pathlib.Path("/etc/bluegreen/openbao")
context = ssl.create_default_context(cafile=str(base / "first" / "ca.pem"))
origin = "https://127.0.0.1:8200"


def request(path, body=None, token=None):
    data = None if body is None else json.dumps(body).encode()
    headers = {"X-Vault-Request": "true", "Content-Type": "application/json"}
    if token:
        headers["X-Vault-Token"] = token
    req = urllib.request.Request(origin + "/v1/" + path, data=data, headers=headers)
    try:
        with urllib.request.urlopen(req, context=context, timeout=10) as response:
            raw = response.read()
            return response.status, json.loads(raw) if raw else {}
    except urllib.error.HTTPError as error:
        return error.code, {}


def login(project, prefix):
    directory = base / project
    status, payload = request(
        "auth/approle/login",
        {
            "role_id": (directory / (prefix + "role_id")).read_text(),
            "secret_id": (directory / (prefix + "secret_id")).read_text(),
        },
    )
    assert status == 200, "AppRole authentication failed"
    return payload["auth"]["client_token"]


writer = login("first", "writer_")
reader = login("first", "")
other = login("second", "writer_")
path = "kv/data/projects/first/env/backend"
value = secrets.token_hex(16)
body = {"data": {"TOKEN": value}, "options": {"cas": 0}}
assert request(path, body, writer)[0] in (200, 204), "writer failed"
status, response = request(path, token=reader)
assert status == 200 and response["data"]["data"]["TOKEN"] == value, "reader failed"
assert request(path, body, reader)[0] == 403, "reader could write"
assert request(path, token=other)[0] == 403, "cross-project read allowed"
assert request("kv/data/projects/second/env/backend", body, writer)[0] == 403, "cross-project write allowed"
assert request("kv/data/projects/first/other", body, writer)[0] == 403, "writer scope too broad"
assert request("auth/token/revoke-self", {}, writer)[0] in (200, 204)
assert request("auth/token/revoke-self", {}, other)[0] in (200, 204)
print("Real OpenBao project AppRole isolation and scoped write passed.")
