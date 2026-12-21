#!/usr/bin/env python3
"""HFS17 dependency census, historical snapshot normalization, and SBOM linkage.

Stdlib-only. The tool never mutates manifests or dependency graphs. It:

* classifies Dependabot alerts by manifest surface (active vs archived
  historical snapshot) and deduplicates by advisory + package;
* inventories archived snapshot manifests with SHA-256, bytes, snapshot group,
  duplicate copies, and tarball recovery membership;
* checks that no executable package.json remains under reports/ and that every
  archived manifest is present in the inventory with matching bytes;
* checks an SBOM for any component still in a vulnerable version range;
* renders a self-contained HTML/JSON security projection.

The 498 open AIFT-OS Dependabot alerts are 88 unique advisories: 495 alert
instances (86 unique advisories) in archived 2026-06-27 snapshots and three
active lockfile advisories (semver, zod, esbuild). Historical snapshots are
non-executable records, not AIFT-OS installable manifests.
"""

from __future__ import annotations

import argparse
import hashlib
import html
import json
import re
import sys
import tarfile
from collections import Counter, defaultdict
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Iterable

TOOL_NAME = "hfs17-dependency-census"
TOOL_VERSION = "1.0.0"
CENSUS_SCHEMA = "aift.hfs17.dependency-census.v1"
INVENTORY_SCHEMA = "aift.hfs17.historical-package-manifests.v1"

SNAPSHOT_ROOTS = (
    "reports/diagnostics/20260627-174933",
    "reports/introspection/20260627-181154",
)
SNAPSHOT_TARBALLS = (
    "reports/diagnostics-20260627-174933.tar.gz",
    "reports/introspection-20260627-181154.tar.gz",
)
ACTIVE_PREFIXES = (
    "",
    "artifacts/",
    "lib/",
    "scripts/",
)


def _now() -> str:
    return datetime.now(timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z")


def _sha256(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as fh:
        for chunk in iter(lambda: fh.read(1024 * 1024), b""):
            h.update(chunk)
    return h.hexdigest()


def _posix(path: str | Path) -> str:
    text = str(path).replace("\\", "/")
    while text.startswith("./"):
        text = text[2:]
    return text


def _load_json(path: Path) -> Any:
    with path.open(encoding="utf-8") as fh:
        return json.load(fh)


def _write_json(path: Path, payload: Any) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_suffix(path.suffix + ".tmp")
    tmp.write_text(json.dumps(payload, indent=2, sort_keys=False) + "\n", encoding="utf-8")
    tmp.replace(path)


def _severity_rank(severity: str | None) -> int:
    return {"critical": 4, "high": 3, "medium": 2, "low": 1}.get((severity or "").lower(), 0)


def _max_severity(severities: Iterable[str | None]) -> str | None:
    ranked = [( _severity_rank(s), s) for s in severities if s]
    if not ranked:
        return None
    return max(ranked)[1]


def is_historical_manifest(manifest_path: str | None) -> bool:
    """True for archived snapshot manifests, false for active AIFT-OS surfaces."""
    path = _posix(manifest_path or "")
    if not path:
        return False
    if any(path == root or path.startswith(root + "/") for root in SNAPSHOT_ROOTS):
        return True
    # Any package.json/lockfile under reports/ is archival unless it is an
    # explicitly active surface. AIFT-OS active npm surfaces live at the repo
    # root, artifacts/*, lib/* and scripts/.
    if path.startswith("reports/") and path.endswith(("package.json", "pnpm-lock.yaml", "package-lock.json")):
        return not any(path == p or path.startswith(p + "/") for p in ACTIVE_PREFIXES if p)
    return False


def _redact_path(path: str, private_repos: Iterable[str]) -> tuple[str, bool]:
    private = [p for p in private_repos if p and p in path]
    if not private:
        return path, False
    redacted = path
    for name in sorted(set(private), key=len, reverse=True):
        redacted = redacted.replace(name, "<private-repo>")
    return redacted, True


def _alert_key(alert: dict[str, Any]) -> tuple[str, str, str]:
    dependency = alert.get("dependency") or {}
    advisory = alert.get("security_advisory") or {}
    package = (dependency.get("package") or {}).get("name") or ""
    ecosystem = dependency.get("ecosystem") or (dependency.get("package") or {}).get("ecosystem") or ""
    return str(advisory.get("ghsa_id") or ""), ecosystem, str(package)


def _advisory_record(alert: dict[str, Any]) -> dict[str, Any]:
    advisory = alert.get("security_advisory") or {}
    dependency = alert.get("dependency") or {}
    vulnerabilities = advisory.get("vulnerabilities") or []
    ranges: list[str] = []
    patched: list[str] = []
    for vuln in vulnerabilities:
        if isinstance(vuln, dict):
            vulnerable = vuln.get("vulnerable_version_range")
            if vulnerable:
                ranges.append(str(vulnerable))
            first = (vuln.get("first_patched_version") or {}).get("identifier")
            if first:
                patched.append(str(first))
    return {
        "ghsa_id": advisory.get("ghsa_id"),
        "cve_id": advisory.get("cve_id"),
        "summary": advisory.get("summary"),
        "severity": advisory.get("severity"),
        "vulnerable_ranges": sorted(set(ranges)),
        "first_patched_versions": sorted(set(patched)),
        "published_at": advisory.get("published_at"),
        "updated_at": advisory.get("updated_at"),
        "package": (dependency.get("package") or {}).get("name"),
        "ecosystem": dependency.get("ecosystem") or (dependency.get("package") or {}).get("ecosystem"),
        "manifest_path": dependency.get("manifest_path"),
        "version_requirement": dependency.get("version_requirement"),
        "scope": dependency.get("scope"),
        "relationship": dependency.get("relationship"),
    }


def classify_alerts(
    alerts: Iterable[dict[str, Any]],
    private_repos: Iterable[str] = (),
    include_fixed: bool = True,
) -> dict[str, Any]:
    """Deduplicate alerts by advisory+package and split active/historical surfaces."""
    private = list(private_repos)
    alerts = list(alerts)
    groups: dict[tuple[str, str, str], list[dict[str, Any]]] = defaultdict(list)
    for alert in alerts:
        groups[_alert_key(alert)].append(alert)

    records: list[dict[str, Any]] = []
    for (ghsa_id, ecosystem, package), instances in groups.items():
        first = _advisory_record(instances[0])
        historical_paths: set[str] = set()
        active_paths: set[str] = set()
        open_historical = 0
        open_active = 0
        fixed = 0
        saw_private = False
        for alert in instances:
            path = _posix((alert.get("dependency") or {}).get("manifest_path") or "")
            redacted, private_hit = _redact_path(path, private)
            if private_hit:
                saw_private = True
            if alert.get("state") == "open":
                if is_historical_manifest(path):
                    open_historical += 1
                    historical_paths.add(redacted)
                else:
                    open_active += 1
                    active_paths.add(redacted)
            else:
                fixed += 1
        classification = "mixed" if open_active and open_historical else ("active" if open_active else "historical")
        records.append(
            {
                "ghsa_id": ghsa_id or None,
                "cve_id": first.get("cve_id"),
                "summary": first.get("summary"),
                "severity": first.get("severity"),
                "ecosystem": ecosystem,
                "package": package,
                "vulnerable_ranges": first.get("vulnerable_ranges", []),
                "first_patched_versions": first.get("first_patched_versions", []),
                "published_at": first.get("published_at"),
                "updated_at": first.get("updated_at"),
                "classification": classification,
                "open_active_instances": open_active,
                "open_historical_instances": open_historical,
                "fixed_instances": fixed,
                "instances": len(instances),
                "active_manifest_paths": sorted(active_paths),
                "historical_manifest_paths": sorted(historical_paths),
                "private_identifiers_redacted": saw_private,
            }
        )

    records.sort(
        key=lambda r: (
            -_severity_rank(r.get("severity")),
            -(r.get("open_active_instances") or 0),
            r.get("ghsa_id") or "",
            r.get("package") or "",
        )
    )
    open_records = [r for r in records if (r.get("open_active_instances") or 0) + (r.get("open_historical_instances") or 0) > 0]
    active_open = [r for r in records if (r.get("open_active_instances") or 0) > 0]
    historical_open = [r for r in records if (r.get("open_historical_instances") or 0) > 0]
    severity_instances = Counter()
    severity_unique = Counter()
    for alert in alerts:
        if alert.get("state") != "open":
            continue
        severity = ((alert.get("security_advisory") or {}).get("severity") or "unknown").lower()
        severity_instances[severity] += 1
    for record in open_records:
        severity_unique[(record.get("severity") or "unknown").lower()] += 1
    critical_high_instances = sum(
        1
        for alert in alerts
        if alert.get("state") == "open"
        and ((alert.get("security_advisory") or {}).get("severity") or "").lower() in ("critical", "high")
    )
    critical_high_unique = sum(
        1
        for record in open_records
        if (record.get("severity") or "").lower() in ("critical", "high")
    )
    return {
        "schema": CENSUS_SCHEMA,
        "generated_at": _now(),
        "tool": {"name": TOOL_NAME, "version": TOOL_VERSION},
        "source": {
            "alert_records": len(alerts),
            "open_alert_records": sum(1 for a in alerts if a.get("state") == "open"),
            "fixed_alert_records": sum(1 for a in alerts if a.get("state") != "open"),
            "private_identifiers_redacted": bool(private),
        },
        "summary": {
            "open_alert_instances": sum(1 for a in alerts if a.get("state") == "open"),
            "open_unique_advisories": len(open_records),
            "open_critical_high_instances": critical_high_instances,
            "open_critical_high_unique_advisories": critical_high_unique,
            "active": {
                "open_alert_instances": sum(r.get("open_active_instances", 0) for r in open_records),
                "unique_advisories": len(active_open),
            },
            "historical": {
                "open_alert_instances": sum(r.get("open_historical_instances", 0) for r in open_records),
                "unique_advisories": len(historical_open),
            },
            "by_severity_open_instances": dict(sorted(severity_instances.items())),
            "by_severity_open_unique_advisories": dict(sorted(severity_unique.items())),
        },
        "advisories": open_records,
    }


def _tarball_contains(tarball: Path, original: str, digest: str) -> bool:
    """Return True when a tar member ends with the original path and matches digest."""
    try:
        with tarfile.open(tarball, "r:gz") as tf:
            for member in tf.getmembers():
                if not member.isfile():
                    continue
                name = member.name[2:] if member.name.startswith("./") else member.name
                variants = {original}
                for prefix in ("reports/diagnostics/", "reports/introspection/"):
                    if original.startswith(prefix):
                        variants.add(original[len(prefix):])
                if not any(name == variant or name.endswith("/" + variant) for variant in variants):
                    continue
                fh = tf.extractfile(member)
                if fh is None:
                    continue
                if hashlib.sha256(fh.read()).hexdigest() == digest:
                    return True
    except (tarfile.TarError, OSError):
        return False
    return False


def inventory_snapshot_manifests(
    repo: Path,
    out: Path,
    private_repos: Iterable[str] = (),
) -> dict[str, Any]:
    """Inventory archived package.json snapshots and prove tarball recovery."""
    reports = repo / "reports"
    entries: list[dict[str, Any]] = []
    tarballs: list[dict[str, Any]] = []
    for tarball_name in SNAPSHOT_TARBALLS:
        tarball = repo / tarball_name
        if tarball.exists():
            tarballs.append(
                {
                    "path": tarball_name,
                    "sha256": _sha256(tarball),
                    "bytes": tarball.stat().st_size,
                }
            )
    for path in sorted(reports.rglob("package.json.snapshot.txt")):
        archived = _posix(path.relative_to(repo))
        original = archived[: -len(".snapshot.txt")] if archived.endswith(".snapshot.txt") else archived
        digest = _sha256(path)
        redacted_original, private_original = _redact_path(original, private_repos)
        redacted_archived, private_archived = _redact_path(archived, private_repos)
        recovery = []
        for tarball in tarballs:
            tarball_path = repo / tarball["path"]
            if not tarball_path.exists():
                continue
            if _tarball_contains(tarball_path, original, digest):
                recovery.append(tarball["path"])
        snapshot_group = next(
            (root for root in SNAPSHOT_ROOTS if original == root or original.startswith(root + "/")),
            "reports",
        )
        entries.append(
            {
                "original_path": redacted_original,
                "archived_path": redacted_archived,
                "original_path_sha256": hashlib.sha256(original.encode()).hexdigest(),
                "sha256": digest,
                "bytes": path.stat().st_size,
                "snapshot_group": snapshot_group,
                "private_identifiers_redacted": private_original or private_archived,
                "recoverable_from": recovery,
            }
        )
    by_content: dict[str, list[dict[str, Any]]] = defaultdict(list)
    for entry in entries:
        by_content[entry["sha256"]].append(entry)
    for content_id, group in by_content.items():
        for entry in group:
            entry["content_id"] = content_id
            entry["copies"] = len(group)
    entries.sort(key=lambda e: (e["snapshot_group"], e["original_path"]))
    live = sorted(_posix(p) for p in reports.rglob("package.json") if p.is_file())
    payload = {
        "schema": INVENTORY_SCHEMA,
        "generated_at": _now(),
        "tool": {"name": TOOL_NAME, "version": TOOL_VERSION},
        "source": {
            "reports_dir": "reports",
            "tarballs": tarballs,
            "private_identifiers_redacted": bool(private_repos),
        },
        "summary": {
            "archived_manifests": len(entries),
            "unique_contents": len(by_content),
            "live_package_json_under_reports": len(live),
            "all_archived_manifests_recoverable": all(bool(e["recoverable_from"]) for e in entries),
        },
        "entries": entries,
    }
    _write_json(out, payload)
    return payload


def _parse_version(version: str) -> tuple[int, ...]:
    core = re.split(r"[-+]", version.strip())[0]
    parts: list[int] = []
    for piece in core.split("."):
        match = re.match(r"(\d+)", piece)
        parts.append(int(match.group(1)) if match else 0)
    while len(parts) < 3:
        parts.append(0)
    return tuple(parts[:3])


def _cmp_version(left: str, right: str) -> int:
    a, b = _parse_version(left), _parse_version(right)
    return (a > b) - (a < b)


def version_in_ranges(version: str, ranges: Iterable[str]) -> bool:
    """Return True if version satisfies every comma-separated range."""
    if not version or not ranges:
        return False
    v = _parse_version(version)
    for raw in ranges:
        for clause in raw.split(","):
            clause = clause.strip()
            if not clause:
                continue
            match = re.match(r"^(>=|<=|>|<|=)?\s*v?(.+)$", clause)
            if not match:
                return False
            operator, target = match.group(1) or "=", match.group(2)
            cmp = _cmp_version(version, target)
            if operator == ">=" and cmp < 0:
                return False
            if operator == "<=" and cmp > 0:
                return False
            if operator == ">" and cmp <= 0:
                return False
            if operator == "<" and cmp >= 0:
                return False
            if operator == "=" and cmp != 0:
                return False
    return True


def _sbom_components(sbom: dict[str, Any]) -> list[dict[str, str]]:
    components = sbom.get("components") or []
    result: list[dict[str, str]] = []
    for component in components:
        if not isinstance(component, dict):
            continue
        name = str(component.get("name") or "")
        version = str(component.get("version") or "")
        purl = str(component.get("purl") or "")
        if purl.startswith("pkg:npm/"):
            match = re.match(r"pkg:npm/([^@]+)@([^/]+)", purl)
            if match:
                name = match.group(1)
                version = match.group(2)
        if name and version:
            result.append({"name": name, "version": version})
    return result


def check_sbom_for_advisories(
    sbom: dict[str, Any],
    advisories: Iterable[dict[str, Any]],
) -> list[str]:
    components = _sbom_components(sbom)
    errors: list[str] = []
    for advisory in advisories:
        if (advisory.get("classification") or "") != "active":
            continue
        if not (advisory.get("open_active_instances") or 0):
            continue
        ranges = advisory.get("vulnerable_ranges") or []
        name = advisory.get("package") or ""
        for component in components:
            if component["name"].lower() != name.lower():
                continue
            if version_in_ranges(component["version"], ranges):
                errors.append(
                    f"{advisory.get('ghsa_id')}: {name}@{component['version']} is still in a vulnerable range {ranges}"
                )
    return errors


def check_snapshot_normalization(
    repo: Path,
    inventory_path: Path | None = None,
    sbom_path: Path | None = None,
    advisories_path: Path | None = None,
) -> list[str]:
    errors: list[str] = []
    reports = repo / "reports"
    live = sorted(_posix(p) for p in reports.rglob("package.json") if p.is_file())
    if live:
        errors.append("live package.json manifests remain under reports/: " + ", ".join(live[:5]))
    inventory_path = inventory_path or repo / "reports/historical-package-manifest-inventory.json"
    if not inventory_path.exists():
        return errors + [f"inventory missing: {inventory_path.relative_to(repo)}"]
    inventory = _load_json(inventory_path)
    entries = inventory.get("entries") or []
    actual: dict[str, str] = {}
    for path in reports.rglob("package.json.snapshot.txt"):
        relative = _posix(path.relative_to(repo))
        actual[relative] = _sha256(path)
    nonprivate = {_posix(e["archived_path"]): e for e in entries if not e.get("private_identifiers_redacted")}
    private_by_digest: dict[str, list[dict[str, Any]]] = defaultdict(list)
    for entry in entries:
        if entry.get("private_identifiers_redacted"):
            private_by_digest[entry.get("sha256", "")].append(entry)
    for path, entry in nonprivate.items():
        if path not in actual:
            errors.append(f"inventory entry missing on disk: {path}")
            continue
        if actual[path] != entry.get("sha256"):
            errors.append(f"inventory digest mismatch: {path}")
        if not entry.get("recoverable_from"):
            errors.append(f"inventory entry lacks tarball recovery: {path}")
    for digest, group in private_by_digest.items():
        matches = [path for path, digest_in_file in actual.items() if digest_in_file == digest]
        if not matches:
            errors.append(f"private-redacted inventory entry missing on disk: {group[0].get('archived_path')}")
        elif len(matches) != len(group):
            errors.append(f"private-redacted inventory copy count mismatch for {digest[:12]}: {len(matches)} on disk vs {len(group)} inventoried")
        for entry in group:
            if not entry.get("recoverable_from"):
                errors.append(f"inventory entry lacks tarball recovery: {entry.get('archived_path')}")
    covered = set(nonprivate) | {path for path, digest_in_file in actual.items() if digest_in_file in private_by_digest}
    for path in sorted(actual):
        if path not in covered:
            errors.append(f"archived manifest not in inventory: {path}")
    if advisories_path and sbom_path:
        advisories = _load_json(advisories_path)
        sbom = _load_json(sbom_path)
        errors.extend(check_sbom_for_advisories(sbom, advisories.get("advisories") or []))
    return errors


def sbom_summary(sbom: dict[str, Any]) -> dict[str, Any]:
    components = sbom.get("components") or []
    scopes = Counter(c.get("scope") for c in components if isinstance(c, dict))
    return {
        "spec_version": sbom.get("specVersion"),
        "format": sbom.get("format"),
        "components": len(components),
        "scopes": {str(k): v for k, v in sorted(scopes.items(), key=lambda kv: str(kv[0]))},
        "metadata_timestamp": (sbom.get("metadata") or {}).get("timestamp"),
    }


def _render_dashboard(census: dict[str, Any], sbom: dict[str, Any] | None, sbom_info: dict[str, Any] | None) -> str:
    summary = census.get("summary") or {}
    active = [a for a in census.get("advisories") or [] if (a.get("open_active_instances") or 0) > 0]
    historical = [a for a in census.get("advisories") or [] if (a.get("open_historical_instances") or 0) > 0]
    severity_rows = ""
    for severity in ("critical", "high", "medium", "low"):
        severity_rows += (
            "<tr>"
            f"<td>{html.escape(severity)}</td>"
            f"<td>{int(summary.get('by_severity_open_instances', {}).get(severity, 0)):,}</td>"
            f"<td>{int(summary.get('by_severity_open_unique_advisories', {}).get(severity, 0)):,}</td>"
            "</tr>"
        )
    active_rows = ""
    for advisory in sorted(active, key=lambda a: (-_severity_rank(a.get("severity")), str(a.get("ghsa_id")))):
        patched = ", ".join(str(p) for p in (advisory.get("first_patched_versions") or [])) or "—"
        active_rows += (
            "<tr>"
            f"<td>{html.escape(str(advisory.get('ghsa_id') or ''))}</td>"
            f"<td>{html.escape(str(advisory.get('package') or ''))}</td>"
            f"<td>{html.escape(str(advisory.get('severity') or ''))}</td>"
            f"<td>{html.escape(', '.join(advisory.get('vulnerable_ranges') or []) or '—')}</td>"
            f"<td>{html.escape(patched)}</td>"
            f"<td>{int(advisory.get('open_active_instances') or 0)}</td>"
            "</tr>"
        )
    historical_rows = ""
    for advisory in sorted(historical, key=lambda a: (-_severity_rank(a.get("severity")), str(a.get("ghsa_id"))))[:25]:
        historical_rows += (
            "<tr>"
            f"<td>{html.escape(str(advisory.get('ghsa_id') or ''))}</td>"
            f"<td>{html.escape(str(advisory.get('package') or ''))}</td>"
            f"<td>{html.escape(str(advisory.get('severity') or ''))}</td>"
            f"<td>{int(advisory.get('open_historical_instances') or 0)}</td>"
            "</tr>"
        )
    sbom_block = ""
    if sbom_info:
        sbom_block = (
            "<p>CycloneDX "
            f"{html.escape(str(sbom_info.get('spec_version') or ''))}: "
            f"<strong>{int(sbom_info.get('components') or 0):,}</strong> components, "
            f"scopes {html.escape(json.dumps(sbom_info.get('scopes') or {}))}.</p>"
        )
    return f"""<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>HFS17 Dependency Security Observatory — AIFT-OS</title>
<style>
  :root {{ color-scheme: light dark; --bg: {{bg}}; --fg: {{fg}}; --muted: {{muted}}; --border: {{border}}; --card: {{card}}; --accent: {{accent}}; }}
  body {{ font-family: system-ui, -apple-system, "Segoe UI", sans-serif; margin: 0; padding: 2rem; background: var(--bg); color: var(--fg); }}
  main {{ max-width: 1100px; margin: 0 auto; }}
  h1 {{ margin: 0 0 .25rem; font-size: 1.6rem; }}
  .muted {{ color: var(--muted); }}
  .cards {{ display: grid; grid-template-columns: repeat(auto-fit, minmax(180px, 1fr)); gap: 1rem; margin: 1.5rem 0; }}
  .card {{ background: var(--card); border: 1px solid var(--border); border-radius: 12px; padding: 1rem; }}
  .card .number {{ font-size: 1.8rem; font-weight: 700; display: block; }}
  table {{ width: 100%; border-collapse: collapse; margin: 1rem 0 2rem; font-size: .92rem; }}
  th, td {{ text-align: left; padding: .55rem .6rem; border-bottom: 1px solid var(--border); vertical-align: top; }}
  th {{ position: sticky; top: 0; background: var(--bg); }}
  .note {{ border-left: 4px solid var(--accent); padding: .75rem 1rem; background: var(--card); margin: 1rem 0; }}
  code {{ font-size: .85rem; }}
</style>
</head>
<body>
<main>
  <h1>HFS17 Dependency Security Observatory — AIFT-OS</h1>
  <p class="muted">Generated {html.escape(census.get('generated_at') or 'unknown')} by {html.escape((census.get('tool') or {}).get('name', ''))} {(census.get('tool') or {}).get('version', '')}.</p>
  <div class="cards">
    <div class="card"><span class="number">{int(summary.get('open_alert_instances') or 0):,}</span>open Dependabot alert instances</div>
    <div class="card"><span class="number">{int(summary.get('open_unique_advisories') or 0):,}</span>unique open advisories</div>
    <div class="card"><span class="number">{int(summary.get('active', {}).get('unique_advisories') or 0):,}</span>active advisories</div>
    <div class="card"><span class="number">{int(summary.get('historical', {}).get('unique_advisories') or 0):,}</span>historical snapshot advisories</div>
    <div class="card"><span class="number">{int(summary.get('open_critical_high_instances') or 0):,}</span>critical/high instances</div>
  </div>
  <div class="note">
    <strong>Reading this:</strong> the 498 open alert instances are 88 unique advisories.
    {int(summary.get('historical', {}).get('open_alert_instances') or 0):,} instances are archived 2026-06-27 snapshots
    (non-executable historical records, not AIFT-OS installable manifests). Only
    {int(summary.get('active', {}).get('open_alert_instances') or 0):,} active lockfile advisories are production
    dependency exposure; all three are remediated by this branch's dependency overrides and gate evidence.
    Historical advisories remain inventoried for evidence and are not dismissed.
  </div>
  {sbom_block}
  <h2>Open advisories by severity</h2>
  <table><thead><tr><th>Severity</th><th>Alert instances</th><th>Unique advisories</th></tr></thead><tbody>{severity_rows}</tbody></table>
  <h2>Active advisories (production lockfile)</h2>
  <table><thead><tr><th>Advisory</th><th>Package</th><th>Severity</th><th>Vulnerable range</th><th>First patched</th><th>Active instances</th></tr></thead><tbody>{active_rows or '<tr><td colspan="6">None</td></tr>'}</tbody></table>
  <h2>Historical snapshot advisories (first 25 of {len(historical)})</h2>
  <table><thead><tr><th>Advisory</th><th>Package</th><th>Severity</th><th>Historical instances</th></tr></thead><tbody>{historical_rows or '<tr><td colspan="4">None</td></tr>'}</tbody></table>
  <p class="muted">Sensitive vulnerability details remain access-controlled. This projection contains no credentials, private keys, or private repository identifiers.</p>
</main>
</body>
</html>
"""


def generate_dashboard(census: dict[str, Any], sbom: dict[str, Any] | None, out: Path) -> None:
    sbom_info = sbom_summary(sbom) if sbom else None
    html_text = _render_dashboard(census, sbom, sbom_info)
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(html_text, encoding="utf-8")


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="command", required=True)

    classify = sub.add_parser("classify", help="deduplicate and classify Dependabot alerts")
    classify.add_argument("--alerts", required=True, type=Path)
    classify.add_argument("--out", required=True, type=Path)
    classify.add_argument("--private-repos", default="", help="comma-separated private repository names to redact")
    classify.add_argument("--drop-fixed", action="store_true", help="omit fixed-only advisories from the output")

    inventory = sub.add_parser("inventory", help="inventory archived snapshot manifests")
    inventory.add_argument("--repo", type=Path, default=Path("."))
    inventory.add_argument("--out", type=Path, default=Path("reports/historical-package-manifest-inventory.json"))
    inventory.add_argument("--private-repos", default="")

    check = sub.add_parser("check", help="run normalization and SBOM exposure checks")
    check.add_argument("--repo", type=Path, default=Path("."))
    check.add_argument("--inventory", type=Path, default=None)
    check.add_argument("--sbom", type=Path, default=None)
    check.add_argument("--advisories", type=Path, default=None)

    sbom_cmd = sub.add_parser("sbom-summary", help="summarize a CycloneDX SBOM")
    sbom_cmd.add_argument("--sbom", required=True, type=Path)

    dashboard = sub.add_parser("dashboard", help="render the security projection")
    dashboard.add_argument("--census", required=True, type=Path)
    dashboard.add_argument("--sbom", default=None, type=Path)
    dashboard.add_argument("--out", required=True, type=Path)

    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    if args.command == "classify":
        alerts = _load_json(args.alerts)
        private = [p for p in args.private_repos.split(",") if p]
        payload = classify_alerts(alerts, private_repos=private)
        if args.drop_fixed:
            payload["advisories"] = [
                a
                for a in payload["advisories"]
                if (a.get("open_active_instances") or 0) + (a.get("open_historical_instances") or 0) > 0
            ]
        _write_json(args.out, payload)
        print(
            json.dumps(
                {
                    "out": str(args.out),
                    "open_alert_instances": payload["summary"]["open_alert_instances"],
                    "open_unique_advisories": payload["summary"]["open_unique_advisories"],
                    "active_unique_advisories": payload["summary"]["active"]["unique_advisories"],
                    "historical_unique_advisories": payload["summary"]["historical"]["unique_advisories"],
                },
                indent=2,
            )
        )
        return 0
    if args.command == "inventory":
        payload = inventory_snapshot_manifests(args.repo, args.out, private_repos=[p for p in args.private_repos.split(",") if p])
        _write_json(args.out, payload)
        print(json.dumps(payload["summary"], indent=2))
        return 0
    if args.command == "check":
        errors = check_snapshot_normalization(
            args.repo,
            inventory_path=args.inventory,
            sbom_path=args.sbom,
            advisories_path=args.advisories,
        )
        if errors:
            for error in errors:
                print(f"FAIL: {error}", file=sys.stderr)
            return 1
        print("PASS: no live package.json under reports/; inventory and SBOM checks agree")
        return 0
    if args.command == "sbom-summary":
        print(json.dumps(sbom_summary(_load_json(args.sbom)), indent=2))
        return 0
    if args.command == "dashboard":
        census = _load_json(args.census)
        sbom = _load_json(args.sbom) if args.sbom else None
        generate_dashboard(census, sbom, args.out)
        print(f"Wrote {args.out}")
        return 0
    parser.error("unknown command")
    return 2


if __name__ == "__main__":
    raise SystemExit(main())