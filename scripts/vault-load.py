#!/usr/bin/env python3
"""Loads secrets into Vault and lets the cluster read them.

Run on your own machine. It asks for a Vault token that may manage sign-in
methods and policies. Nothing is stored or printed. Safe to run again.

    scripts/vault-load.py           database secrets and the image pull token,
                                    after scripts/setup-database.sh;
                                    then delete hci-db-secrets.yaml
    scripts/vault-load.py editor    Google sign-in and keys for the editor
"""
import base64
import getpass
import json
import os
import re
import secrets as randomness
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
RESEND_SERVER = {"HCI_SMTP_HOST": "smtp.resend.com", "HCI_SMTP_PORT": "465", "HCI_SMTP_USERNAME": "resend"}


def read_env(path):
    """Reads KEY=value lines, as the compose settings file has them."""
    found = {}
    try:
        for line in open(path, encoding="utf-8"):
            if m := re.match(r"([A-Z0-9_]+)=(.*)$", line.strip()):
                found[m.group(1)] = m.group(2).strip().strip("\"'")
    except FileNotFoundError:
        pass
    return found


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


def stored(token, name):
    """What Vault already holds for a secret, or {}."""
    found = call(token, "GET", f"{MOUNT}/data/{PREFIX}/{name}", ok=(404,))
    return ((found or {}).get("data") or {}).get("data") or {}


def editor_secrets(token):
    """Google sign-in for the editor, and two random keys that stay the same once made.

    The keys are not replaced on a rerun: changing HCI_SECRETS_KEY would make the
    provider keys stored in the editor unreadable.
    """
    env = read_env(os.environ.get("HCI_ENV_FILE", "deploy/compose/.env"))
    client_id = env.get("HCI_ADMIN_OIDC_CLIENT_ID", "")
    client_secret = env.get("HCI_ADMIN_OIDC_CLIENT_SECRET", "")
    if client_id and client_secret:
        answer = input("Use the Google sign-in from deploy/compose/.env? [Y/n] ").strip().lower()
        if answer in ("n", "no"):
            client_id = client_secret = ""
    if not (client_id and client_secret):
        client_id = input("Google client ID: ").strip()
        client_secret = getpass.getpass("Google client secret (hidden): ").strip()
    if not client_id or not client_secret:
        sys.exit("Both the Google client ID and secret are needed.")

    admin = stored(token, "hci-admin")
    keys = stored(token, "hci-keys")
    return {
        "hci-admin": {
            "HCI_ADMIN_OIDC_CLIENT_ID": client_id,
            "HCI_ADMIN_OIDC_CLIENT_SECRET": client_secret,
            "HCI_ADMIN_SESSION_KEY": admin.get("HCI_ADMIN_SESSION_KEY") or randomness.token_hex(32),
        },
        "hci-keys": {"HCI_SECRETS_KEY": keys.get("HCI_SECRETS_KEY") or randomness.token_hex(32)},
    }


def mail_secrets():
    """Resend over SMTP. Its server settings are fixed; the API key you type is the login secret."""
    sender = input("Send from (an address on your verified domain, e.g. Dhawal Host <blog@dhawalhost.com>): ").strip()
    typed = getpass.getpass("Resend API key (hidden): ").strip()
    if not sender or not typed:
        sys.exit("Both the from address and the API key are needed.")
    settings = dict(RESEND_SERVER)
    settings["HCI_SMTP_PASSWORD"] = typed
    settings["HCI_MAIL_FROM"] = sender
    return {"hci-smtp": settings}


def main():
    if not ADDR.startswith("https://") and not ADDR.startswith("http://127.0.0.1"):
        sys.exit("VAULT_ADDR must be https.")
    extra = sys.argv[1:] in (["editor"], ["mail"])
    editor = sys.argv[1:] == ["editor"]
    mail = sys.argv[1:] == ["mail"]
    if sys.argv[1:] and not extra:
        sys.exit("Usage: scripts/vault-load.py [editor|mail]")
    if not extra and not os.path.exists(FILE):
        sys.exit(f"{FILE} is not here. Run scripts/setup-database.sh to make it, or\n"
                 "scripts/vault-load.py editor for the editor secrets.")
    secrets = {} if extra else read_secrets(FILE)
    token = os.environ.get("VAULT_TOKEN") or getpass.getpass(f"Vault token for {ADDR} (hidden): ")
    github = ""
    if not extra:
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

    if editor:
        secrets = editor_secrets(token)
    if mail:
        secrets = mail_secrets()

    for name, data in secrets.items():
        call(token, "POST", f"{MOUNT}/data/{PREFIX}/{name}", {"data": data})
        print(f"Stored {MOUNT}/{PREFIX}/{name}")
    if mail:
        print("\nThe mail secret is in Vault. Turn mail on in deploy/helm/hci/values.yaml.")
    if editor:
        print("\nThe editor secrets are in Vault. Turn the editor on in deploy/helm/hci/values.yaml.")
    elif not mail and "ghcr" not in secrets:
        print("No GitHub token given: the cluster cannot pull the private image until you add one.")
    if not extra:
        print(f"\nDone. Now delete {FILE}.")


if __name__ == "__main__":
    main()
