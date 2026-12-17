#!/usr/bin/env python3
"""Loads the database secrets into Vault and lets the cluster read them.

Run on your own machine after scripts/setup-database.sh. It asks for a Vault
token that may manage sign-in methods and policies, and for a GitHub token with
read:packages to pull the image. Neither is stored or printed. Safe to run again.

    scripts/vault-load.py

Then delete hci-db-secrets.yaml.
"""
import base64
import getpass
import json
import os
import re
import sys
import urllib.error
import urllib.request

ADDR = os.environ.get("VAULT_ADDR", "https://vault.dhawalhost.com").rstrip("/")
MOUNT = os.environ.get("HCI_VAULT_MOUNT", "secret")
PREFIX = os.environ.get("HCI_VAULT_PREFIX", "hci")
ROLE = os.environ.get("HCI_VAULT_ROLE", "hci")
NAMESPACE = os.environ.get("HCI_NAMESPACE", "hci")
ACCOUNT = os.environ.get("HCI_VAULT_ACCOUNT", "hci-vault")
GITHUB_USER = os.environ.get("HCI_GITHUB_USER", "dhawalhost")
FILE = os.environ.get("HCI_SECRETS_FILE", "hci-db-secrets.yaml")


def read_secrets(path):
    """Reads the file setup-database.sh writes: one stringData key per Secret."""
    found = {}
    name = None
    for line in open(path, encoding="utf-8"):
        line = line.rstrip("\n")
        if m := re.match(r"metadata: \{name: ([a-z0-9-]+),", line):
            name = m.group(1)
        elif name and (m := re.match(r"  ([A-Z_]+): '(.*)'$", line)):
            found.setdefault(name, {})[m.group(1)] = m.group(2).replace("''", "'")
    missing = {"hci-migrate", "hci-app", "hci-blog"} - found.keys()
    if missing:
        sys.exit(f"{path} has no {', '.join(sorted(missing))}. Run scripts/setup-database.sh first.")
    return found


def call(token, method, path, body=None, ok=()):
    request = urllib.request.Request(
        f"{ADDR}/v1/{path}",
        data=None if body is None else json.dumps(body).encode(),
        method=method,
        headers={"X-Vault-Token": token, "User-Agent": "hci-setup", "Content-Type": "application/json"},
    )
    try:
        with urllib.request.urlopen(request, timeout=30) as response:
            raw = response.read()
            return json.loads(raw) if raw else {}
    except urllib.error.HTTPError as error:
        if error.code in ok:
            return None
        # The path and status only: a request body holds secrets.
        sys.exit(f"Vault refused {method} {path}: HTTP {error.code}")
    except urllib.error.URLError as error:
        sys.exit(f"Cannot reach {ADDR}: {error.reason}")


def main():
    if not ADDR.startswith("https://") and not ADDR.startswith("http://127.0.0.1"):
        sys.exit("VAULT_ADDR must be https.")
    secrets = read_secrets(FILE)
    token = os.environ.get("VAULT_TOKEN") or getpass.getpass(f"Vault token for {ADDR} (hidden): ")
    github = os.environ.get("HCI_GITHUB_TOKEN")
    if github is None:
        github = getpass.getpass("GitHub token with read:packages (hidden, empty to skip): ")
    if github:
        auth = base64.b64encode(f"{GITHUB_USER}:{github.strip()}".encode()).decode()
        secrets["ghcr"] = {".dockerconfigjson": json.dumps({"auths": {"ghcr.io": {"auth": auth}}})}

    mounts = call(token, "GET", "sys/mounts")
    mount = (mounts.get("data") or mounts).get(f"{MOUNT}/")
    if not mount or mount.get("type") != "kv" or (mount.get("options") or {}).get("version") != "2":
        sys.exit(f"Vault has no KV version 2 store at {MOUNT}/.")

    methods = call(token, "GET", "sys/auth")
    if "kubernetes/" not in (methods.get("data") or methods):
        call(token, "POST", "sys/auth/kubernetes", {"type": "kubernetes"})
        # Vault runs in the cluster, so it uses its own account to check tokens.
        call(token, "POST", "auth/kubernetes/config", {"kubernetes_host": "https://kubernetes.default.svc"})
        print("Turned on Kubernetes sign-in.")
    else:
        print("Kubernetes sign-in is already on; its settings are unchanged.")

    policy = f'path "{MOUNT}/data/{PREFIX}/*" {{\n  capabilities = ["read"]\n}}\n'
    call(token, "PUT", "sys/policies/acl/hci-read", {"policy": policy})
    call(token, "POST", f"auth/kubernetes/role/{ROLE}", {
        "bound_service_account_names": [ACCOUNT],
        "bound_service_account_namespaces": [NAMESPACE],
        "token_policies": ["hci-read"],
        "audience": "vault",
        "token_ttl": "10m",
    })
    print(f"Only {NAMESPACE}/{ACCOUNT} may read {MOUNT}/{PREFIX}/*.")

    for name, data in secrets.items():
        call(token, "POST", f"{MOUNT}/data/{PREFIX}/{name}", {"data": data})
        print(f"Stored {MOUNT}/{PREFIX}/{name}")
    if "ghcr" not in secrets:
        print("No GitHub token given: the cluster cannot pull the private image until you add one.")
    print(f"\nDone. Now delete {FILE}.")


if __name__ == "__main__":
    main()
