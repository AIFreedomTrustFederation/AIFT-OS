"""Bounded read-only Dependabot inventory; never dismisses or repairs alerts."""
from .core import Blocked, repo_ok

SEVERITIES = ("critical", "high", "medium", "low")
PAGE_SIZE = 15


def scan(api, repo):
    """Prioritize severe open alerts. A full page is explicitly incomplete."""
    repo_ok(repo)
    alerts, seen, capped = [], set(), []
    for severity in SEVERITIES:
        path = (f"/repos/{repo}/dependabot/alerts?state=open&severity={severity}"
                f"&per_page={PAGE_SIZE}")
        batch = api.request("GET", path)
        if not isinstance(batch, list) or len(batch) > PAGE_SIZE:
            raise Blocked("Invalid Dependabot alert response")
        if len(batch) == PAGE_SIZE:
            capped.append(severity)
        for item in batch:
            if not isinstance(item, dict):
                raise Blocked("Invalid Dependabot alert")
            number = item.get("number")
            dependency = item.get("dependency")
            vulnerability = item.get("security_vulnerability")
            advisory = item.get("security_advisory")
            if (type(number) is not int or number <= 0 or number in seen
                    or item.get("state") != "open"
                    or not all(isinstance(x, dict)
                               for x in (dependency, vulnerability, advisory))
                    or vulnerability.get("severity") != severity):
                raise Blocked("Invalid or duplicate Dependabot alert")
            package = dependency.get("package")
            patch = vulnerability.get("first_patched_version")
            if not isinstance(package, dict) or (patch is not None
                                                  and not isinstance(patch, dict)):
                raise Blocked("Invalid Dependabot dependency")
            fields = {"ecosystem": package.get("ecosystem"), "package": package.get("name"),
                      "manifest_path": dependency.get("manifest_path"),
                      "ghsa_id": advisory.get("ghsa_id"),
                      "affected_range": vulnerability.get("vulnerable_version_range")}
            if any(not isinstance(v, str) or not 0 < len(v) <= 2048
                   for v in fields.values()):
                raise Blocked("Invalid Dependabot alert fields")
            fixed = patch.get("identifier") if patch is not None else None
            if patch is not None and (not isinstance(fixed, str) or not 0 < len(fixed) <= 256):
                raise Blocked("Invalid Dependabot patched version")
            seen.add(number)
            alerts.append({"number": number, "severity": severity, **fields,
                           "first_patched_version": fixed,
                           "disposition": "review_required",
                           "url": f"https://github.com/{repo}/security/dependabot/{number}"})
    return {"status": "bounded_sample" if capped else "open_alerts_read",
            "coverage_complete": not capped, "capped_severities": capped,
            "alerts": sorted(alerts, key=lambda a: (SEVERITIES.index(a["severity"]), a["number"])),
            "remediation_verified": False}
