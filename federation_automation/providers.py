"""Local-first inference providers for the AIFT Federation Automation worker.

The default provider that executes inference is the local Aetherion llama-server
at a literal loopback address (default ``http://127.0.0.1:18080``), protected
by an owner-private API key file. It never contacts the legacy services on
8080/8794 or the paired browser gateway on 8796, and it never follows redirects,
so the key cannot be forwarded to another origin.

External dispatch (operator-approved 2026-12-02, record on www #82) is off by default and
needs three explicit opt-ins: the provider listed in AIFT_EXTERNAL_PROVIDERS,
the repository listed in AIFT_EXTERNAL_REPOS, and the job naming the provider.
The OpenAI and Anthropic adapters call only their fixed HTTPS API origins,
read keys only from the environment (OPENAI_API_KEY / ANTHROPIC_API_KEY) or an
owner-private *_FILE, never follow redirects, refuse prompts that contain
credential-like material, and use bounded timeouts and retries. Keys never
enter results, receipts, logs or exceptions. No engine provisions keys; only
the operator adds them on the worker host. The engine:gpt / engine:claude
handoff adapters remain available and make no network call. The worker never
falls back from local inference to an external provider: a job runs only on
the provider it names.
"""
import time
import hashlib
import ipaddress
import json
import os
import re
from urllib.error import HTTPError, URLError
from urllib.parse import urlsplit
from urllib.request import HTTPRedirectHandler, Request, build_opener

from .core import Blocked, read_private
from .receipts import SECRET

DEFAULT_ENDPOINT = "http://127.0.0.1:18080"
LEGACY_PORTS = frozenset((8080, 8794))  # preserved; never addressed by this worker
GATEWAY_PORT = 8796  # browser gateway requires origin/Host/bearer/pairing; not a worker API
ENGINES = ("gpt", "claude")
MAX_PROMPT = 32768
MAX_RESPONSE = 1024 * 1024


class ProviderUnavailable(Blocked):
    """Local inference is offline or failed; the job stays recoverable.

    The message contains "network" so execution receipts classify it as
    UNAVAILABLE rather than as a failed engineering result.
    """

    def __init__(self, reason="local inference network or response failure"):
        super().__init__(reason if "network" in reason else reason + " (network)")


class NoRedirects(HTTPRedirectHandler):
    def redirect_request(self, *_args, **_kwargs):
        return None  # A redirect is answered as an HTTP error, never followed.


def sha256(data):
    return hashlib.sha256(data).hexdigest()


def endpoint_ok(url):
    """Accept only a literal loopback http origin that is not a reserved service."""
    if not isinstance(url, str) or len(url) > 64:
        raise Blocked("Inference endpoint must be a literal loopback origin")
    parts = urlsplit(url)
    host = parts.hostname or ""
    try:
        loopback = ipaddress.ip_address(host).is_loopback
    except ValueError:
        loopback = False  # names such as "localhost" can be remapped
    try:
        port = parts.port
    except ValueError:
        port = None
    if (parts.scheme != "http" or not loopback or port is None or parts.username
            or parts.password or parts.path not in ("", "/") or parts.query or parts.fragment):
        raise Blocked("Inference endpoint must be a literal loopback origin")
    if port in LEGACY_PORTS or port == GATEWAY_PORT:
        raise Blocked("Inference endpoint is a reserved legacy or gateway port")
    netloc = f"[{host}]:{port}" if ":" in host else f"{host}:{port}"
    return "http://" + netloc


def _api_key(path):
    key = read_private(path).strip()
    if not 16 <= len(key) <= 4096 or any(c < 0x21 or c > 0x7e for c in key):
        raise Blocked("Inference API key file is malformed")
    return key.decode("ascii")


class AetherionLocal:
    """OpenAI-compatible llama-server chat completions on loopback only."""

    name = "aetherion-local"
    executes = True

    def __init__(self, key_path, endpoint=DEFAULT_ENDPOINT, model="aetherion",
                 timeout=120, opener=None):
        self.endpoint = endpoint_ok(endpoint)
        if not key_path:
            raise Blocked("Inference API key file missing")
        if not isinstance(model, str) or not 0 < len(model) <= 120:
            raise Blocked("Invalid model name")
        self.key_path, self.model = key_path, model
        self.timeout = max(5, min(int(timeout), 600))
        self.opener = opener or build_opener(NoRedirects)

    def _call(self, method, path, body=None):
        data = None if body is None else json.dumps(body, allow_nan=False).encode()
        headers = {"Authorization": "Bearer " + _api_key(self.key_path),
                   "Accept": "application/json", "User-Agent": "aift-federation-automation/0.1"}
        if data is not None:
            headers["Content-Type"] = "application/json"
        request = Request(self.endpoint + path, data=data, headers=headers, method=method)
        try:
            with self.opener.open(request, timeout=self.timeout) as response:
                raw = response.read(MAX_RESPONSE + 1)
        except HTTPError as error:
            if error.code in (401, 403):
                raise Blocked("Local inference rejected the API key") from None
            raise ProviderUnavailable(f"local inference HTTP {error.code}") from None
        except (URLError, OSError, TimeoutError):
            raise ProviderUnavailable() from None
        if len(raw) > MAX_RESPONSE:
            raise ProviderUnavailable("local inference response too large")
        return data or b"", raw

    def health(self):
        _, raw = self._call("GET", "/health")
        try:
            status = json.loads(raw).get("status")
        except (ValueError, AttributeError):
            status = None
        return {"provider": self.name, "endpoint": self.endpoint, "ready": status == "ok"}

    def complete(self, prompt, max_tokens=512):
        if not isinstance(prompt, str) or not 0 < len(prompt) <= MAX_PROMPT:
            raise Blocked("Prompt must be non-empty bounded text")
        if not isinstance(max_tokens, int) or isinstance(max_tokens, bool) or not 1 <= max_tokens <= 4096:
            raise Blocked("max_tokens outside 1..4096")
        sent, raw = self._call("POST", "/v1/chat/completions", {
            "model": self.model, "messages": [{"role": "user", "content": prompt}],
            "max_tokens": max_tokens, "temperature": 0, "stream": False})
        try:
            reply = json.loads(raw)
            content = reply["choices"][0]["message"]["content"]
        except (ValueError, KeyError, IndexError, TypeError):
            raise ProviderUnavailable("local inference returned a malformed response") from None
        if not isinstance(content, str):
            raise ProviderUnavailable("local inference returned a malformed response")
        model = reply.get("model") if isinstance(reply.get("model"), str) else self.model
        return {"provider": self.name, "endpoint": self.endpoint, "model": model[:120],
                "executed": True, "request_sha256": sha256(sent),
                "response_sha256": sha256(raw), "content": content,
                "source": f"{self.name}@{self.endpoint} model={model[:120]}"}


class EngineHandoff:
    """Opt-in GPT/Claude dispatch as a handoff record; no network, no external key."""

    executes = False

    def __init__(self, engine):
        if engine not in ENGINES:
            raise Blocked("Unknown engine")
        self.name = "engine:" + engine

    def complete(self, prompt, max_tokens=512):
        if not isinstance(prompt, str) or not 0 < len(prompt) <= MAX_PROMPT:
            raise Blocked("Prompt must be non-empty bounded text")
        record = json.dumps({"engine": self.name, "prompt": prompt, "max_tokens": max_tokens},
                            sort_keys=True).encode()
        # Dispatched is not executed: the receipt for this is a proposal, never credit.
        return {"provider": self.name, "executed": False, "status": "dispatched_pending_return",
                "request_sha256": sha256(record), "response_sha256": None,
                "content": None, "source": self.name + " (handoff, not executed)"}


EXTERNAL = {
    # name: (fixed origin, path, key env var, model env var)
    "openai": ("https://api.openai.com", "/v1/chat/completions", "OPENAI_API_KEY", "AIFT_OPENAI_MODEL"),
    "anthropic": ("https://api.anthropic.com", "/v1/messages", "ANTHROPIC_API_KEY", "AIFT_ANTHROPIC_MODEL"),
}
RETRYABLE = frozenset((408, 409, 425, 429, 500, 502, 503, 504, 529))
# Conservative heuristic, not a data-loss-prevention guarantee. Block before I/O.
PROMPT_CREDENTIAL = re.compile(
    r"\bbearer\s+\S+|\b(?:[A-Z0-9_]*(?:API[_-]?KEY|TOKEN|PASSWORD|PASSWD|SECRET|CREDENTIAL|PRIVATE[_-]?KEY)[A-Z0-9_]*)"
    r"\s*[=:]\s*\S+", re.I)



class ExternalAPI:
    """Real OpenAI / Anthropic dispatch behind explicit config and per-job opt-in."""

    executes = True

    def __init__(self, name, env, opener=None, sleep=time.sleep, timeout=60, retries=2):
        if name not in EXTERNAL:
            raise Blocked("Unknown external provider")
        self.name = name
        self.origin, self.path, key_var, model_var = EXTERNAL[name]
        self.model = env.get(model_var, "")
        if not isinstance(self.model, str) or not 0 < len(self.model) <= 120 or SECRET.search(self.model):
            raise Blocked(f"{model_var} must name the model explicitly")
        self._key_env, self._key_file = env.get(key_var, ""), env.get(key_var + "_FILE", "")
        if not (self._key_env or self._key_file):
            raise Blocked(f"{key_var} not configured")
        self.opener = opener or build_opener(NoRedirects)
        self.sleep, self.timeout = sleep, max(5, min(int(timeout), 300))
        self.retries = max(0, min(int(retries), 2))

    def _key(self):
        if self._key_file:
            key = read_private(self._key_file).strip()
        else:
            key = self._key_env.strip().encode()
        if not 16 <= len(key) <= 4096 or any(c < 0x21 or c > 0x7e for c in key):
            raise Blocked("External API key is malformed")
        return key.decode("ascii")

    def _request(self, prompt, max_tokens):
        if self.name == "openai":
            body = {"model": self.model, "messages": [{"role": "user", "content": prompt}],
                    "max_completion_tokens": max_tokens}
            headers = {"Authorization": "Bearer " + self._key()}
        else:
            body = {"model": self.model, "max_tokens": max_tokens,
                    "messages": [{"role": "user", "content": prompt}]}
            headers = {"x-api-key": self._key(), "anthropic-version": "2023-06-01"}
        headers.update({"Content-Type": "application/json", "Accept": "application/json",
                        "User-Agent": "aift-federation-automation/0.1"})
        return json.dumps(body, allow_nan=False).encode(), headers

    @staticmethod
    def _content(name, reply):
        if name == "openai":
            content = reply["choices"][0]["message"]["content"]
        else:
            blocks = reply["content"]
            if not isinstance(blocks, list) or not blocks:
                raise TypeError
            content = "".join(b.get("text", "") for b in blocks
                              if isinstance(b, dict) and b.get("type") == "text")
        if not isinstance(content, str) or not content.strip():
            raise TypeError
        return content

    def complete(self, prompt, max_tokens=512):
        if not isinstance(prompt, str) or not 0 < len(prompt) <= MAX_PROMPT:
            raise Blocked("Prompt must be non-empty bounded text")
        if SECRET.search(prompt) or PROMPT_CREDENTIAL.search(prompt):
            raise Blocked("Prompt contains credential-like material; refusing external dispatch")
        if not isinstance(max_tokens, int) or isinstance(max_tokens, bool) or not 1 <= max_tokens <= 4096:
            raise Blocked("max_tokens outside 1..4096")
        data, headers = self._request(prompt, max_tokens)
        last = "network"
        for attempt in range(self.retries + 1):
            if attempt:
                self.sleep(min(30, 2 ** attempt))
            request = Request(self.origin + self.path, data=data, headers=headers, method="POST")
            try:
                with self.opener.open(request, timeout=self.timeout) as response:
                    raw = response.read(MAX_RESPONSE + 1)
            except HTTPError as error:
                if error.code in (401, 403):
                    raise Blocked(f"{self.name} rejected the API key") from None
                if error.code not in RETRYABLE:
                    raise Blocked(f"{self.name} refused the request (HTTP {error.code})") from None
                last = f"HTTP {error.code}"
                continue
            except (URLError, OSError, TimeoutError):
                last = "network"
                continue
            if len(raw) > MAX_RESPONSE:
                raise Blocked(f"{self.name} response too large")
            try:
                reply = json.loads(raw)
                content = self._content(self.name, reply)
            except (ValueError, KeyError, IndexError, TypeError, AttributeError):
                raise Blocked(f"{self.name} returned a malformed response") from None
            model = reply.get("model") if isinstance(reply.get("model"), str) else self.model
            return {"provider": self.name, "endpoint": self.origin, "model": model[:120],
                    "executed": True, "request_sha256": sha256(data),
                    "response_sha256": sha256(raw), "content": content,
                    "source": f"{self.name}@{self.origin} model={model[:120]}"}
        raise ProviderUnavailable(f"{self.name} unavailable after bounded retries ({last})")


class Registry:
    """Allow-listed providers. Unknown names fail closed; there is no silent fallback."""

    def __init__(self, providers, external_repos=()):
        self.providers = {p.name: p for p in providers}
        self.external_repos = frozenset(external_repos)

    @classmethod
    def from_env(cls, env=None):
        env = os.environ if env is None else env
        providers = []
        if env.get("AIFT_AETHERION_API_KEY_FILE"):
            providers.append(AetherionLocal(env["AIFT_AETHERION_API_KEY_FILE"],
                                            env.get("AIFT_AETHERION_URL", DEFAULT_ENDPOINT),
                                            env.get("AIFT_AETHERION_MODEL", "aetherion")))
        for engine in filter(None, (e.strip() for e in env.get("AIFT_ENGINE_DISPATCH", "").split(","))):
            providers.append(EngineHandoff(engine))  # unknown engine names raise Blocked
        for name in filter(None, (e.strip() for e in env.get("AIFT_EXTERNAL_PROVIDERS", "").split(","))):
            providers.append(ExternalAPI(name, env))  # unknown names or missing config raise
        repos = {r.strip() for r in env.get("AIFT_EXTERNAL_REPOS", "").split(",") if r.strip()}
        return cls(providers, repos)

    def get(self, name="aetherion-local", repo=None):
        if name not in self.providers:
            raise Blocked("Provider not enabled: " + str(name)[:40])
        if name in EXTERNAL and repo not in self.external_repos:
            raise Blocked("Repository not in external dispatch scope")
        return self.providers[name]

    def status(self):
        return {"providers": sorted(self.providers),
                "local_inference": "aetherion-local" in self.providers,
                "engine_handoff": sorted(n for n, p in self.providers.items() if not p.executes),
                "external_api": sorted(n for n in self.providers if n in EXTERNAL),
                "external_repos": sorted(self.external_repos)}
