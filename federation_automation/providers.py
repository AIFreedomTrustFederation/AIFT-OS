"""Local-first inference providers for the AIFT Federation Automation worker.

The only provider that executes inference is the local Aetherion llama-server
at a literal loopback address (default ``http://127.0.0.1:18080``), protected
by an owner-private API key file. It never contacts the legacy services on
8080/8794 or the paired browser gateway on 8796, and it never follows redirects,
so the key cannot be forwarded to another origin.

GPT and Claude dispatch is optional and off by default. It does not call any
external AI API and reads no external AI key: an enabled engine adapter only
produces a bounded, operation-bound handoff record for that engine to pick up
through the existing coordination process. Core operation never requires it,
and the worker never falls back from local inference to an external engine.
"""
import hashlib
import ipaddress
import json
import os
from urllib.error import HTTPError, URLError
from urllib.parse import urlsplit
from urllib.request import HTTPRedirectHandler, Request, build_opener

from .core import Blocked, read_private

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


class Registry:
    """Allow-listed providers. Unknown names fail closed; there is no silent fallback."""

    def __init__(self, providers):
        self.providers = {p.name: p for p in providers}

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
        return cls(providers)

    def get(self, name="aetherion-local"):
        if name not in self.providers:
            raise Blocked("Provider not enabled: " + str(name)[:40])
        return self.providers[name]

    def status(self):
        return {"providers": sorted(self.providers),
                "local_inference": "aetherion-local" in self.providers,
                "external_dispatch": sorted(n for n, p in self.providers.items() if not p.executes),
                "external_ai_keys_read": False}
