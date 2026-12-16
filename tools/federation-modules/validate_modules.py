#!/usr/bin/env python3
"""Validate federation module manifests and the acceptance baseline.

Standard library only, so it runs offline and on Termux. Checks each
repository's aift.repo.json (or .aift/repo.json) against
schemas/aift.repo.schema.json, then checks the modules as one federation:
unique module IDs, every native dependency and required capability resolvable
to a declared module, executable (non-placeholder) verify commands, and
portable workspace paths.

Usage:
  validate_modules.py --workspace "$AIFT_WORKSPACE"      # every sibling checkout
  validate_modules.py --manifest a/aift.repo.json ...    # explicit manifests
  validate_modules.py --baseline registry/acceptance-baseline.json
"""
from __future__ import annotations

import argparse
import json
import os
import re
import sys
from pathlib import Path

HERE = Path(__file__).resolve()
SCHEMA_PATH = HERE.parents[2] / 'schemas' / 'aift.repo.schema.json'
CLASSES = ('verified', 'partial', 'failed', 'unverified')
# Commands that exit 0 without testing anything.
PLACEHOLDER = re.compile(r'^\s*(git status( --short)?|true|:|exit 0|echo\b.*)\s*$')
MACHINE_PATH = re.compile(r'(^|[^$\w{])(/data/data/|/home/[^/$]+/|/Users/[^/$]+/|[A-Z]:\\)')
HEAD = re.compile(r'^[0-9a-f]{40}$')


def _type_ok(value, expected):
    return {
        'object': isinstance(value, dict),
        'array': isinstance(value, list),
        'string': isinstance(value, str),
        'boolean': isinstance(value, bool),
        'integer': isinstance(value, int) and not isinstance(value, bool),
    }[expected]


def check_schema(value, schema, root, where='$'):
    """Validate the JSON Schema subset used by aift.repo.schema.json."""
    if '$ref' in schema:
        node = root
        for part in schema['$ref'].lstrip('#/').split('/'):
            node = node[part]
        return check_schema(value, node, root, where)
    errors = []
    if 'type' in schema and not _type_ok(value, schema['type']):
        return [f'{where}: expected {schema["type"]}']
    if 'const' in schema and value != schema['const']:
        errors.append(f'{where}: must equal {schema["const"]!r}')
    if 'enum' in schema and value not in schema['enum']:
        errors.append(f'{where}: {value!r} not in {schema["enum"]}')
    if isinstance(value, str):
        if len(value) < schema.get('minLength', 0):
            errors.append(f'{where}: empty')
        if 'pattern' in schema and not re.search(schema['pattern'], value):
            errors.append(f'{where}: {value!r} does not match {schema["pattern"]}')
    if isinstance(value, list):
        if len(value) < schema.get('minItems', 0):
            errors.append(f'{where}: needs at least {schema["minItems"]} item(s)')
        for i, item in enumerate(value):
            if 'items' in schema:
                errors += check_schema(item, schema['items'], root, f'{where}[{i}]')
    if isinstance(value, dict):
        for key in schema.get('required', []):
            if key not in value:
                errors.append(f'{where}: missing {key}')
        for key, sub in schema.get('properties', {}).items():
            if key in value:
                errors += check_schema(value[key], sub, root, f'{where}.{key}')
    return errors


def find_manifest(repo: Path) -> Path | None:
    for candidate in (repo / 'aift.repo.json', repo / '.aift' / 'repo.json'):
        if candidate.is_file():
            return candidate
    return None


def check_manifest(path: Path, schema) -> tuple[dict | None, list[str]]:
    try:
        data = json.loads(path.read_text(encoding='utf-8'))
    except (OSError, json.JSONDecodeError) as exc:
        return None, [f'{path}: unreadable: {exc}']
    errors = [f'{path}: {e}' for e in check_schema(data, schema, schema)]
    commands = data.get('commands') if isinstance(data.get('commands'), dict) else {}
    module = data.get('module') if isinstance(data.get('module'), dict) else {}
    for label, command in (('commands.verify', commands.get('verify')),
                           ('module.lifecycle.verify', (module.get('lifecycle') or {}).get('verify'))):
        if isinstance(command, str) and PLACEHOLDER.match(command):
            errors.append(f'{path}: {label} is a placeholder that tests nothing: {command!r}')
    if commands.get('verify') and module.get('lifecycle', {}).get('verify') not in (None, commands['verify']):
        errors.append(f'{path}: module.lifecycle.verify differs from commands.verify')
    locations = [('workspacePath', data.get('workspacePath'))]
    locations += [(f'federation.{k}', v) for k, v in (data.get('federation') or {}).items()]
    for label, value in locations:
        if isinstance(value, str) and MACHINE_PATH.search(value):
            errors.append(f'{path}: {label} is a machine-specific path: {value!r}')
    return data, errors


def check_federation(modules: dict[str, tuple[Path, dict]]) -> list[str]:
    errors = []
    ids, provided = {}, {}
    for name, (path, data) in modules.items():
        module = data.get('module') or {}
        module_id = module.get('id')
        if module_id is None:
            continue
        if module_id in ids:
            errors.append(f'{path}: module id {module_id} already declared by {ids[module_id]}')
        ids[module_id] = name
        for capability in module.get('provides', []):
            provided.setdefault(capability, name)
    for name, (path, data) in modules.items():
        module = data.get('module') or {}
        for dep in module.get('dependencies', {}).get('native', []):
            if dep not in ids:
                errors.append(f'{path}: native dependency {dep} is not a declared module')
        for capability in module.get('requires', []):
            if capability not in provided:
                errors.append(f'{path}: required capability {capability} is provided by no module')
    return errors


def check_baseline(path: Path) -> list[str]:
    try:
        data = json.loads(path.read_text(encoding='utf-8'))
    except (OSError, json.JSONDecodeError) as exc:
        return [f'{path}: unreadable: {exc}']
    errors = []
    if data.get('classification') != list(CLASSES):
        errors.append(f'{path}: classification must be {list(CLASSES)}')
    counts = {c: 0 for c in CLASSES}
    for i, entry in enumerate(data.get('modules', [])):
        where = f'{path}: modules[{i}]'
        status = entry.get('status')
        if status not in CLASSES:
            errors.append(f'{where}: status {status!r} not in {list(CLASSES)}')
            continue
        counts[status] += 1
        if not HEAD.match(str(entry.get('head', ''))):
            errors.append(f'{where}: head must be an exact 40-character commit')
        if status != 'unverified' and not entry.get('gates'):
            errors.append(f'{where}: {status} needs executed gate evidence')
        for gate in entry.get('gates', []):
            if gate.get('result') not in ('pass', 'fail', 'not-run'):
                errors.append(f'{where}: gate {gate.get("id")} result must be pass, fail or not-run')
        results = {g.get('result') for g in entry.get('gates', [])}
        if status == 'verified' and results != {'pass'}:
            errors.append(f'{where}: verified requires every gate to pass')
        if status == 'failed' and 'fail' not in results:
            errors.append(f'{where}: failed requires a failing gate')
    private = data.get('private', {})
    for c in CLASSES:
        counts[c] += int(private.get(c, 0))
    summary = data.get('summary', {})
    if {c: summary.get(c) for c in CLASSES} != counts:
        errors.append(f'{path}: summary {summary} does not match entries {counts}')
    if summary.get('total') != sum(counts.values()):
        errors.append(f'{path}: summary.total {summary.get("total")} != {sum(counts.values())}')
    return errors


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument('--workspace', type=Path, help='directory of repository checkouts')
    parser.add_argument('--manifest', type=Path, action='append', default=[])
    parser.add_argument('--baseline', type=Path)
    parser.add_argument('--expect', type=int, help='fail unless exactly this many manifests are found')
    args = parser.parse_args(argv)

    schema = json.loads(SCHEMA_PATH.read_text(encoding='utf-8'))
    paths = list(args.manifest)
    if args.workspace:
        for repo in sorted(p for p in args.workspace.iterdir() if p.is_dir()):
            manifest = find_manifest(repo)
            if manifest:
                paths.append(manifest)
    if not paths and not args.baseline:
        parser.error('give --workspace, --manifest or --baseline')

    errors, modules = [], {}
    for path in paths:
        data, problems = check_manifest(path, schema)
        errors += problems
        if data is not None:
            modules[data.get('name', str(path))] = (path, data)
    if args.expect is not None and len(paths) != args.expect:
        errors.append(f'expected {args.expect} manifests, found {len(paths)}')
    if len(modules) > 1:
        errors += check_federation(modules)
    if args.baseline:
        errors += check_baseline(args.baseline)

    if errors:
        print('\n'.join(errors), file=sys.stderr)
        print(f'Module validation failed: {len(errors)} problem(s).', file=sys.stderr)
        return 1
    caps = sum(len(d.get('module', {}).get('provides', [])) for _, d in modules.values())
    print(f'Validated {len(modules)} module manifest(s), {caps} provided capabilities'
          + (' and the acceptance baseline.' if args.baseline else '.'))
    return 0


if __name__ == '__main__':
    sys.exit(main())
