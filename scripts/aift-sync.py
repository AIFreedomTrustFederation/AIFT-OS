#!/usr/bin/env python3
"""One-time V23 source migration. Does not run commissioning scripts or alter services."""
import argparse
import base64
import hashlib
import json
import os
import re
import stat
import subprocess
import sys
from pathlib import Path

REPO = 'AIFreedomTrustFederation/VPS'
PR = 56
BRANCH = 'gpt/v22-sovereign-backup-verifier'
BASE_HEAD = '39422117ddb6a5ec78280f488b8bb52fe5e4e878'
PREFIX = 'scripts/sovereign-server/commissioning'
NAMES = ('aift-server-bootstrap.sh', 'aift-register-server.sh',
         'aift-server-control.py', 'aift-server-auth.sh',
         'aift-server-worker.sh', 'aift-server-aetherion.sh',
         'aift-server-backup.py')
BUNDLE = 'aift-v23-source-bundle.txt'
MAX_BYTES = 256 * 1024
README = b'''# V22 device commissioning source snapshot\n\nThese seven scripts are preserved from the operator's original Termux\ncommissioning environment. They are source inputs to V23, not a portable\ninstaller or independently approved production release. Some contain\nrevision pins, local paths, fixed ports, and first-install-only behavior.\nThe managed inference launch was blocked by memory admission. Do not rerun\nthese scripts against a running installation merely to update it.\n\nGit is the canonical source. The installed operational copies and private\nruntime state remain separate until a reviewed lifecycle installer exists.\nDo not commit generated bundles, model weights, keys, tokens, databases,\nlogs, or backup snapshots. Reuse canonical paths; do not create renamed\nscript copies for routine updates. Delete only verified redundant transfer\ncopies after comparing bytes against Git; preserve differing files.\n\nSee docs/sovereign-server-commissioning.md for acceptance boundaries.\n'''

# Conservative pattern scan; not a substitute for reviewing source before publication.
PATTERNS = [
    (r'-----BEGIN (?:[A-Z0-9 ]+ )?PRIVATE KEY-----', 'private key material'),
    (r'\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|sk-(?:proj-|ant-)?[A-Za-z0-9_-]{20,}|AKIA[A-Z0-9]{16})\b', 'credential-like token'),
    (r'\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b', 'JWT-like value'),
    (r'''(?im)\b(?:[A-Z0-9_]*(?:TOKEN|SECRET|PASSWORD|API_KEY|PRIVATE_KEY)(?![A-Z0-9_]))\s*[:=]\s*['"]([A-Za-z0-9_+/=.-]{20,})['"]''', 'literal credential-like assignment'),
    (r'(?i)\bBearer\s+[A-Za-z0-9_+/=.-]{24,}\b', 'literal bearer credential'),
]

class Blocked(Exception):
    pass

def require(ok, message):
    if not ok:
        raise Blocked(message)

def sha(raw):
    return hashlib.sha256(raw).hexdigest()

def read_regular(path):
    flags = os.O_RDONLY | getattr(os, 'O_NOFOLLOW', 0) | getattr(os, 'O_NONBLOCK', 0)
    with os.fdopen(os.open(path, flags), 'rb') as stream:
        info = os.fstat(stream.fileno())
        require(stat.S_ISREG(info.st_mode) and info.st_uid == os.getuid(), f'Not an owned regular file: {path.name}')
        require(info.st_size <= MAX_BYTES * 8, f'File too large: {path.name}')
        return stream.read(MAX_BYTES * 8 + 1)

def source_scan(name, raw):
    require(0 < len(raw) <= MAX_BYTES and b'\0' not in raw, f'Invalid source size or binary: {name}')
    content = raw.decode('utf-8')
    for pattern, reason in PATTERNS:
        require(not re.search(pattern, content), f'Secret scan blocked {name}: {reason}. Review locally; nothing uploaded.')
    if name.endswith('.py'):
        compile(raw, name, 'exec')
    elif name.endswith('.sh'):
        result = subprocess.run(['bash', '-n'], input=raw, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        require(result.returncode == 0, f'Bash syntax failed: {name}')

def expected_bundle(sources):
    manifest = [{'file': name, 'bytes': len(sources[name]), 'sha256': sha(sources[name])} for name in NAMES]
    parts = ['\n========== ' + name + ' ==========\n' + sources[name].decode('utf-8') for name in NAMES]
    return (json.dumps(manifest, indent=2) + '\n' + '\n'.join(parts)).encode('utf-8')

def api(endpoint, method='GET', payload=None, paginate=False):
    cmd = ['gh', 'api', '--hostname', 'github.com', '--method', method]
    if paginate:
        cmd += ['--paginate', '--slurp']
    cmd += [endpoint]
    if payload is not None:
        cmd += ['--input', '-']
    result = subprocess.run(cmd, input=None if payload is None else json.dumps(payload), text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=60)
    require(result.returncode == 0, f'GitHub {method} failed: {endpoint.split("?")[0]}. Inspect gh auth or PR state; no cleanup.')
    return json.loads(result.stdout)

def remote_bytes(commit, path):
    data = api(f'repos/{REPO}/contents/{path}?ref={commit}')
    require(isinstance(data, dict) and data.get('type') == 'file' and data.get('encoding') == 'base64', f'Unexpected remote file: {path}')
    return base64.b64decode(data['content'])

def git_ref():
    return api(f'repos/{REPO}/git/ref/heads/{BRANCH}')['object']['sha']

def reviewed_pr():
    pr = api(f'repos/{REPO}/pulls/{PR}')
    require(pr['state'] == 'open' and pr['draft'] and not pr.get('merged'), 'PR #56 is no longer an open draft; coordinate before editing.')
    require(pr['head']['ref'] == BRANCH and pr['head']['repo']['full_name'].lower() == REPO.lower(), 'Unexpected PR head repository or branch.')
    require(pr['base']['ref'] == 'main' and pr['base']['repo']['full_name'].lower() == REPO.lower(), 'Unexpected PR base.')
    return pr

def verify_all(commit, entries):
    for path, raw in entries.items():
        require(remote_bytes(commit, path) == raw, f'Remote bytes differ: {path}')

def remove_if_identical(path, expected):
    # Shared Downloads are not an adversarial filesystem sandbox; avoid concurrent edits.
    try:
        before = path.lstat()
        if not stat.S_ISREG(before.st_mode) or path.is_symlink():
            print('PRESERVED nonregular:', path.name)
            return False
        if read_regular(path) != expected:
            print('PRESERVED different:', path.name)
            return False
        after = path.lstat()
        if (before.st_dev, before.st_ino, before.st_size, before.st_mtime_ns) != (after.st_dev, after.st_ino, after.st_size, after.st_mtime_ns):
            print('PRESERVED changed:', path.name)
            return False
        path.unlink()
        print('REMOVED verified duplicate:', path)
        return True
    except OSError:
        print('PRESERVED unreadable or unavailable:', path.name)
        return False
    except Blocked:
        print('PRESERVED unsafe:', path.name)
        return False

def duplicate_base(name, candidates):
    for canonical in candidates:
        p = Path(canonical)
        if re.fullmatch(re.escape(p.stem) + r'(?:\s*\(\d+\)|-\d+)?' + re.escape(p.suffix), name):
            return canonical
    return None

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--reviewed', action='store_true', help='Confirm local review of all seven sources for credentials and private data')
    args = parser.parse_args()
    home = Path.home()
    tools = home / 'aift-tools'
    require(tools.is_dir() and not tools.is_symlink(), 'Expected installed source directory missing or symlinked.')
    sources = {}
    print('========== V23 SOURCE PREFLIGHT ==========', flush=True)
    for name in NAMES:
        raw = read_regular(tools / name)
        source_scan(name, raw)
        sources[name] = raw
        print('PASS:', name, sha(raw), flush=True)
    bundle = expected_bundle(sources)
    private_bundle = home / BUNDLE
    if private_bundle.exists() or private_bundle.is_symlink():
        require(read_regular(private_bundle) == bundle, 'Private source bundle differs from installed scripts. Preserve both and review.')
    require(args.reviewed, 'Preflight passed. Review the scripts locally for credentials/private data, then rerun with --reviewed. No uploads or deletions yet.')
    entries = {f'{PREFIX}/{name}': raw for name, raw in sources.items()}
    entries[f'{PREFIX}/README.md'] = README
    print('========== GITHUB SOURCE PUBLICATION ==========', flush=True)
    pr = reviewed_pr()
    head = git_ref()
    require(pr['head']['sha'] == head, 'PR head moved during preflight. Retry safely.')
    if head == BASE_HEAD:
        reviews = api(f'repos/{REPO}/pulls/{PR}/reviews?per_page=100', paginate=True)
        require(not any(reviews), 'Reviews now exist; coordinate before changing reviewed code.')
        # Base head is the inspected PR #56 revision; new paths only.
        base = api(f'repos/{REPO}/git/commits/{head}')
        tree = []
        for path, raw in entries.items():
            blob = api(f'repos/{REPO}/git/blobs', 'POST', {'content': base64.b64encode(raw).decode('ascii'), 'encoding': 'base64'})
            tree.append({'path': path, 'mode': '100644', 'type': 'blob', 'sha': blob['sha']})
        created = api(f'repos/{REPO}/git/trees', 'POST', {'base_tree': base['tree']['sha'], 'tree': tree})
        commit = api(f'repos/{REPO}/git/commits', 'POST', {'message': 'Preserve seven V22 device commissioning sources for V23 integration', 'tree': created['sha'], 'parents': [head]})['sha']
        verify_all(commit, entries)
        require(git_ref() == head and reviewed_pr()['head']['sha'] == head, 'PR advanced; no branch update or cleanup.')
        require(not any(api(f'repos/{REPO}/pulls/{PR}/reviews?per_page=100', paginate=True)), 'Review arrived; coordinate before advancing head.')
        api(f'repos/{REPO}/git/refs/heads/{BRANCH}', 'PATCH', {'sha': commit, 'force': False})
    else:
        # Idempotent retry: only proceed if all expected bytes already exist on head.
        commit = head
        verify_all(commit, entries)
    require(git_ref() == commit and reviewed_pr()['head']['sha'] == commit, 'Remote branch verification failed. No cleanup.')
    verify_all(commit, entries)
    for name, raw in sources.items():
        require(read_regular(tools / name) == raw, f'Installed source changed: {name}. No cleanup.')
    print('GitHub readback: PASS — all seven scripts and README match', flush=True)
    print('Commit:', commit, flush=True)
    print(f'PR: https://github.com/{REPO}/pull/{PR}', flush=True)
    print('========== VERIFIED DUPLICATE CLEANUP ==========', flush=True)
    candidates = dict(sources)
    candidates[BUNDLE] = bundle
    removed = 0
    seen = set()
    for directory in (home / 'storage/downloads', home / 'downloads', Path('/storage/emulated/0/Download')):
        if not directory.is_dir():
            continue
        resolved = directory.resolve()
        if resolved in seen or resolved == tools.resolve() or resolved == home.resolve():
            continue
        seen.add(resolved)
        for path in resolved.iterdir():
            base_name = duplicate_base(path.name, candidates)
            if base_name:
                removed += remove_if_identical(path, candidates[base_name])
    if private_bundle.exists() or private_bundle.is_symlink():
        removed += remove_if_identical(private_bundle, bundle)
    print(json.dumps({'status': 'PASS', 'commit': commit, 'scripts_verified': len(sources), 'duplicates_removed': removed, 'installed_scripts_preserved': True, 'services_modified': False, 'main_modified': False, 'merged': False}, indent=2))
    return 0

# V24: repository-aware incremental publication. Reuses the V23 migration above.
import datetime
import fcntl
import urllib.parse

OWNER = 'AIFreedomTrustFederation'
LIMIT = 2 * 1024 * 1024
FILE_LIMIT = 128 * 1024
COUNT_LIMIT = 40
SAFE_SUFFIX = {'.py','.sh','.bash','.zsh','.js','.mjs','.cjs','.ts','.tsx','.jsx','.css','.scss','.html','.md','.rst','.txt','.json','.toml','.yaml','.yml','.xml','.go','.rs','.c','.h','.cpp','.hpp','.java','.kt','.swift','.sql','.tex','.bib','.svg','.ini','.cfg','.gradle','.properties','.lua','.rb','.ps1','.bat','.cmd'}
SAFE_NAMES = {'Dockerfile','Makefile','LICENSE','NOTICE','COPYING','.gitignore','.gitattributes','.editorconfig'}
DENY_DIR = {'.git','.github','.ssh','.gnupg','.config','.local','.cache','.npm','.gradle','.aift','node_modules','vendor','dist','build','target','coverage','__pycache__','.next','.venv','venv','models','weights','logs','evidence','backups','secrets','credentials','private','downloads','attached_assets','artifacts','tmp','cache','storage','data'}
DENY_NAME = re.compile(r'(?i)(?:^|[._-])(token|secret|password|credential|private|key|keystore|session|conversation|receipt|governance|constitution|trust|identity|security)(?:[._-]|$)')

def git(repo, *args, check=True):
    r = subprocess.run(['git','-C',str(repo),*args], stdout=subprocess.PIPE, stderr=subprocess.PIPE, env={**os.environ,'GIT_OPTIONAL_LOCKS':'0','GIT_NO_LAZY_FETCH':'1','GIT_TERMINAL_PROMPT':'0','GIT_LFS_SKIP_SMUDGE':'1'}, check=False)
    if check and r.returncode:
        raise Blocked('Git metadata check failed: ' + repo.name)
    return r

def gittext(repo,*args):
    return git(repo,*args).stdout.decode('utf-8').strip()

def zero(raw):
    return [x.decode('utf-8') for x in raw.split(b'\0') if x]

def remote_identity(url):
    m = re.fullmatch(r'(?:https://github\.com/|git@github\.com:|ssh://git@github\.com/)('+OWNER+r')/([A-Za-z0-9_.-]+?)(?:\.git)?/?', url, re.I)
    return OWNER+'/'+m.group(2) if m else None

def safe_path(name):
    p=Path(name)
    if not name or p.is_absolute() or '..' in p.parts or '\\' in name or any(ord(c)<32 for c in name): return False
    if any(part.lower() in DENY_DIR for part in p.parts[:-1]): return False
    if p.name.lower().startswith('.env') or DENY_NAME.search(p.name): return False
    if p.name.lower().endswith(('.lock','.pem','.key','.p12','.pfx','.db','.sqlite','.sqlite3','.gguf','.zip','.pdf','.apk')): return False
    if p.name.lower() in {'package-lock.json','pnpm-lock.yaml','yarn.lock','cargo.lock','composer.lock'}: return False
    return p.name in SAFE_NAMES or p.suffix.lower() in SAFE_SUFFIX

def read_candidate(root,name):
    require(safe_path(name),'excluded path')
    p=root
    for part in Path(name).parts:
        p=p/part
        require(not p.is_symlink(),'symlink')
    info=p.lstat()
    require(stat.S_ISREG(info.st_mode) and info.st_uid==os.getuid() and 0<info.st_size<=FILE_LIMIT,'not eligible regular small source')
    raw=read_regular(p)
    require(0<len(raw)<=FILE_LIMIT and b'\0' not in raw,'binary/large source')
    content=raw.decode('utf-8')
    require(not content.startswith('version https://git-lfs.github.com/spec/v1'),'LFS pointer')
    for pattern,reason in PATTERNS:
        require(not re.search(pattern,content),'credential pattern: '+reason)
    # Additional likely secret formats, URL credentials and personal data.
    require(not re.search(r'(?i)(?:https?://[^\s/:]+:[^\s/@]+@|xox[baprs]-[A-Za-z0-9-]{10,}|AIza[A-Za-z0-9_-]{30,})',content),'credential pattern')
    return raw, '100755' if info.st_mode & stat.S_IXUSR else '100644'

def blob_id(raw):
    return hashlib.sha1(b'blob '+str(len(raw)).encode()+b'\0'+raw).hexdigest()

def base_entry(repo,base,name):
    raw=git(repo,'ls-tree','-z',base,'--',':(literal)'+name).stdout
    if not raw: return None
    rows=zero(raw); require(len(rows)==1,'ambiguous base entry')
    meta,path=rows[0].split('\t',1); mode,kind,obj=meta.split()
    require(path==name,'base path mismatch')
    return mode,kind,obj

def base_parents(repo,base,name):
    p=Path(name)
    for parent in p.parents:
        if parent==Path('.'): continue
        ent=base_entry(repo,base,parent.as_posix())
        require(ent is None or ent[1]=='tree','base parent is not directory')

def repo_plan(repo):
    info={'repo':repo.name,'root':str(repo),'files':[],'held':[]}
    try:
        require(gittext(repo,'rev-parse','--show-toplevel')==str(repo.resolve()),'not canonical checkout')
        identity=remote_identity(gittext(repo,'remote','get-url','origin'))
        require(identity is not None and identity.split('/')[1].lower()==repo.name.lower(),'non-Federation or mismatched origin')
        info['repo']=identity
        head=gittext(repo,'rev-parse','HEAD')
        default=git(repo,'symbolic-ref','--quiet','refs/remotes/origin/HEAD',check=False)
        if default.returncode==0:
            ref=default.stdout.decode().strip(); require(ref.startswith('refs/remotes/origin/'),'invalid origin HEAD')
            branch=ref.removeprefix('refs/remotes/origin/')
        else:
            branches=[b for b in ('main','master') if git(repo,'show-ref','--verify','--quiet','refs/remotes/origin/'+b,check=False).returncode==0]
            require(len(branches)==1,'ambiguous default branch')
            branch=branches[0]
        base=gittext(repo,'rev-parse','refs/remotes/origin/'+branch)
        require(re.fullmatch('[0-9a-f]{40}',base) is not None,'unexpected object format')
        info.update(base=base,branch=branch,local_head=head)
        require(git(repo,'merge-base','--is-ancestor',base,head,check=False).returncode==0,'local history diverged or behind; no publication')
        require(not git(repo,'ls-files','-u','-z').stdout,'unmerged files')
        for marker in ('MERGE_HEAD','CHERRY_PICK_HEAD','REVERT_HEAD','rebase-merge','rebase-apply'):
            mark=Path(gittext(repo,'rev-parse','--git-path',marker)); mark=mark if mark.is_absolute() else repo/mark
            require(not mark.exists(),'in-progress Git operation')
        # Net tree delta plus staged-only paths and nonignored new source.
        paths=set(zero(git(repo,'diff','--no-ext-diff','--no-textconv','--no-renames','--name-only','-z',base,head,'--').stdout))
        paths.update(zero(git(repo,'ls-files','--modified','--deleted','-z').stdout))
        paths.update(zero(git(repo,'diff','--cached','--no-ext-diff','--no-textconv','--no-renames','--name-only','-z','HEAD','--').stdout))
        paths.update(zero(git(repo,'ls-files','--others','--exclude-standard','-z').stdout))
        for name in sorted(paths):
            try:
                raw,mode=read_candidate(repo,name)
                old=base_entry(repo,base,name)
                require(old is None or old[1]=='blob' and old[0] in ('100644','100755'),'nonregular base entry')
                base_parents(repo,base,name)
                if old is not None and old[2]==blob_id(raw):
                    if old[0]!=mode: info['held'].append({'path':name,'reason':'mode-only change; manual review'})
                    continue
                info['files'].append({'path':name,'sha256':sha(raw),'blob':blob_id(raw),'bytes':len(raw),'mode':old[0] if old else mode})
            except (Blocked,OSError,UnicodeError) as exc:
                info['held'].append({'path':name,'reason':str(exc) if isinstance(exc,Blocked) else 'missing, deleted, unreadable or nontext; manual review'})
    except (Blocked,OSError,UnicodeError,ValueError) as exc:
        info['blocked']=str(exc) if isinstance(exc,Blocked) else type(exc).__name__
    return info

def plan_path():
    state=Path.home()/'.local/state/aift-sync'; state.mkdir(parents=True,exist_ok=True,mode=0o700)
    require(not state.is_symlink() and state.stat().st_uid==os.getuid(),'unsafe state path')
    state.chmod(0o700)
    return state/'plan.json'

def canonical(obj): return json.dumps(obj,sort_keys=True,separators=(',',':'),ensure_ascii=True).encode()

def write_plan(root, only=None, paths=None):
    require(root.is_dir() and not root.is_symlink(),'workspace missing or symlink')
    groups=[]; budget=0; count=0
    for repo in sorted(root.iterdir()):
        if not repo.is_dir() or repo.is_symlink() or not (repo/'.git').exists() or (only and repo.name.lower()!=only.lower()): continue
        group=repo_plan(repo)
        selected=[]
        for item in group['files']:
            if paths and item['path'] not in paths:
                group['held'].append({'path':item['path'],'reason':'not selected'});continue
            if budget+item['bytes']>LIMIT or count>=COUNT_LIMIT:
                group['held'].append({'path':item['path'],'reason':'batch budget reached'});continue
            selected.append(item); budget+=item['bytes'];count+=1
        group['files']=selected;groups.append(group)
    require(groups,'no matching repositories')
    # Report loose source names, without reading or uploading their contents.
    # The seven known commissioning sources have a separate explicit mapping.
    unmapped=[]
    for directory in (Path.home(), Path.home()/'aift-tools'):
        if not directory.is_dir() or directory.is_symlink(): continue
        for entry in sorted(directory.iterdir()):
            if entry.name.startswith('.') or entry.is_symlink() or not entry.is_file(): continue
            if directory.name=='aift-tools' and entry.name in NAMES: continue
            if safe_path(entry.name) and entry.name not in (BUNDLE,):
                unmapped.append(str(entry.relative_to(Path.home())))
    plan={'version':1,'root':str(root.resolve()),'repos':groups,'bytes':budget,'files':count,'unmapped_source_names':unmapped}
    path=plan_path();tmp=path.with_suffix('.tmp')
    fd=os.open(tmp,os.O_WRONLY|os.O_CREAT|os.O_TRUNC|getattr(os,'O_NOFOLLOW',0),0o600)
    with os.fdopen(fd,'wb') as f: f.write(canonical(plan)+b'\n')
    os.replace(tmp,path)
    for group in groups:
        print(group['repo'], 'eligible:',len(group['files']),'held:',len(group['held']),group.get('blocked',''))
        for f in group['files']: print('  SOURCE',repr(f['path']),f['bytes'])
        for f in group['held']: print('  HELD',repr(f['path']),f['reason'])
    for name in unmapped: print('UNMAPPED (no upload):',repr(name))
    print(json.dumps({'status':'PLAN_ONLY','repos':len(groups),'files':count,'source_bytes':budget,'plan':str(path),'approval_sha256':sha(canonical(plan))},indent=2))
    return plan

def repo_api(repo, path, method='GET', payload=None):
    return api('repos/'+repo+'/'+path,method,payload)

def remote_base(group):
    repo=group['repo']; meta=api('repos/'+repo)
    require(meta['full_name'].lower()==repo.lower() and meta['default_branch']==group['branch'] and not meta.get('archived'),'remote repository/default branch changed')
    ref=repo_api(repo,'git/ref/heads/'+urllib.parse.quote(group['branch'],safe='/'))
    require(ref['object']['sha']==group['base'],'remote branch advanced; refresh/reconcile separately')
    return repo_api(repo,'git/commits/'+group['base'])['tree']['sha']

def verify_remote_entries(repo,commit,entries):
    for item,raw in entries:
        path=urllib.parse.quote(item['path'],safe='/')
        x=repo_api(repo,'contents/'+path+'?ref='+commit)
        require(x.get('type')=='file' and x.get('encoding')=='base64' and x.get('sha')==item['blob'] and base64.b64decode(x['content'])==raw,'remote readback mismatch')

def publish_group(group,entries):
    repo=group['repo']; base=group['base']
    fingerprint=sha(canonical({'base':base,'files':group['files']}))[:24]
    branch='aift/termux-sync-'+fingerprint
    # Matching deterministic PRs include closed ones: never reopen or duplicate.
    prs=repo_api(repo,'pulls?state=all&head='+urllib.parse.quote(OWNER+':'+branch,safe='')+'&per_page=100')
    require(isinstance(prs,list) and len(prs)<=1,'ambiguous prior publication')
    if prs:
        p=prs[0]; require(p['head']['ref']==branch and p['head']['repo']['full_name'].lower()==repo.lower(),'unexpected PR head')
        require(p['base']['ref']==group['branch'],'unexpected PR base')
        prior=repo_api(repo,'git/commits/'+p['head']['sha'])
        require([x['sha'] for x in prior['parents']]==[base],'prior PR head changed')
        delta=repo_api(repo,'compare/'+base+'...'+p['head']['sha'])
        require(delta.get('total_commits')==1 and sorted(f['filename'] for f in delta.get('files',[]))==sorted(i['path'] for i,_ in entries),'prior PR has unexpected changes')
        verify_remote_entries(repo,p['head']['sha'],entries)
        return {'repo':repo,'status':'ALREADY_PUBLISHED','pr':p['html_url'],'state':p['state']}
    tree_base=remote_base(group)
    # Read existing refs via exact prefix (empty array if absent, no ambiguous 404 handling).
    refs=repo_api(repo,'git/matching-refs/heads/'+branch)
    refs=[x for x in refs if x['ref']=='refs/heads/'+branch]
    require(len(refs)<=1,'ambiguous publication branch')
    if refs:
        commit=refs[0]['object']['sha']
        meta=repo_api(repo,'git/commits/'+commit)
        require([p['sha'] for p in meta['parents']]==[base],'existing branch has unexpected history')
        # Ref may be from an interrupted earlier run. Confirm tree delta exactly.
        diff=repo_api(repo,'compare/'+base+'...'+commit)
        require(diff.get('total_commits')==1 and sorted(f['filename'] for f in diff.get('files',[]))==sorted(i['path'] for i,_ in entries),'existing branch contains unexpected changes')
        verify_remote_entries(repo,commit,entries)
    else:
        tree=[]
        for item,raw in entries:
            blob=repo_api(repo,'git/blobs','POST',{'content':base64.b64encode(raw).decode(),'encoding':'base64'})['sha']
            require(blob==item['blob'],'remote blob hash mismatch')
            tree.append({'path':item['path'],'mode':item['mode'],'type':'blob','sha':blob})
        newtree=repo_api(repo,'git/trees','POST',{'base_tree':tree_base,'tree':tree})['sha']
        commit=repo_api(repo,'git/commits','POST',{'message':'Preserve reviewed Termux source changes (incremental sync)','tree':newtree,'parents':[base]})['sha']
        verify_remote_entries(repo,commit,entries)
        remote_base(group)
        result=repo_api(repo,'git/refs','POST',{'ref':'refs/heads/'+branch,'sha':commit})
        require(result['object']['sha']==commit,'branch readback failed')
    remote_base(group)
    p=repo_api(repo,'pulls','POST',{'title':'Termux source synchronization — '+fingerprint,'head':branch,'base':group['branch'],'draft':True,'body':'Operator-reviewed incremental source snapshot. No local checkout changes, force pushes, deletions, dependency/model uploads or deployment. Excluded/held paths are not included. Requires exact-head CI and independent review before merge.'})
    require(p['draft'] and p['head']['sha']==commit and p['base']['ref']==group['branch'],'PR verification failed')
    return {'repo':repo,'status':'DRAFT_PUBLISHED','pr':p['html_url'],'commit':commit}

def publish_plan(approval):
    p=plan_path(); plan=json.loads(p.read_text()); require(sha(canonical(plan))==approval,'plan hash mismatch; review current plan')
    require(plan['version']==1 and 0<plan['files']<=COUNT_LIMIT and 0<plan['bytes']<=LIMIT,'invalid or empty batch')
    root=Path(plan['root']); require(root.resolve()==root,'workspace path changed')
    prepared=[]; total=0; count=0
    for group in plan['repos']:
        if not group['files']: continue
        require(not group.get('blocked'),'blocked repo selected')
        repo=Path(group['root']); require(repo.parent.resolve()==root and not repo.is_symlink(),'unexpected workspace')
        current=repo_plan(repo)
        require(not current.get('blocked') and all(current.get(k)==group.get(k) for k in ('repo','base','branch','local_head')),'repository metadata changed; regenerate plan')
        current_files={x['path']:x for x in current['files']}
        entries=[]
        for item in group['files']:
            require(current_files.get(item['path'])==item,'source changed; regenerate plan')
            raw,_=read_candidate(repo,item['path']); require(sha(raw)==item['sha256'] and blob_id(raw)==item['blob'] and len(raw)==item['bytes'],'source changed during preflight')
            entries.append((item,raw));total+=len(raw);count+=1
        prepared.append((group,entries))
    require(total==plan['bytes'] and count==plan['files'] and total<=LIMIT and count<=COUNT_LIMIT,'batch totals changed')
    results=[]
    for group,entries in prepared:
        try: result=publish_group(group,entries)
        except (Blocked,KeyError,ValueError,OSError,subprocess.SubprocessError) as exc: result={'repo':group['repo'],'status':'HELD','reason':str(exc) if isinstance(exc,Blocked) else type(exc).__name__}
        results.append(result);print(json.dumps(result),flush=True)
    print(json.dumps({'status':'PARTIAL' if any(x['status']=='HELD' for x in results) else 'PUBLISHED','source_bytes_reviewed':total,'results':results,'local_checkout_modified':False,'files_deleted':False,'main_modified':False},indent=2))
    return 2 if any(x['status']=='HELD' for x in results) else 0


def loose_plan(root, emit=True):
    """Compare small loose sources to cached default-branch Git blob IDs.

    Local evidence only: matching blob IDs are candidates, not authorization
    to delete or proof of current remote publication. No network or writes.
    """
    require(root.is_dir() and not root.is_symlink(), 'workspace missing or symlink')
    home = Path.home()
    candidates = []
    held = []
    total = 0
    for directory in (home, home/'aift-tools'):
        if not directory.is_dir() or directory.is_symlink():
            continue
        for entry in sorted(directory.iterdir()):
            if entry.name.startswith('.') or entry.is_symlink() or not entry.is_file():
                continue
            name = entry.relative_to(home).as_posix()
            if name == BUNDLE or (directory.name == 'aift-tools' and entry.name in NAMES):
                continue
            if not safe_path(name):
                continue
            try:
                size = entry.stat().st_size
                require(0 < size <= FILE_LIMIT, 'outside small-source limit')
                require(len(candidates) < 128 and total + size <= LIMIT, 'audit budget reached')
                raw, _ = read_candidate(home, name)
                require(len(raw) == size and total + len(raw) <= LIMIT, 'source size changed')
                candidates.append({'path': name, 'bytes': len(raw), 'sha256': sha(raw),
                                   'blob': blob_id(raw), 'matches': []})
                total += len(raw)
            except (Blocked, OSError, UnicodeError) as exc:
                held.append({'path': name, 'reason': str(exc) if isinstance(exc, Blocked) else 'unreadable or nontext'})
    by_blob = {}
    for item in candidates:
        by_blob.setdefault(item['blob'], []).append(item)
    scanned = []
    skipped = []
    for repo in sorted(root.iterdir()):
        if not repo.is_dir() or repo.is_symlink() or not (repo/'.git').exists():
            continue
        try:
            require(gittext(repo, 'rev-parse', '--show-toplevel') == str(repo.resolve()), 'not canonical checkout')
            identity = remote_identity(gittext(repo, 'remote', 'get-url', 'origin'))
            require(identity is not None and identity.split('/')[1].lower() == repo.name.lower(), 'origin mismatch')
            require(gittext(repo, 'rev-parse', '--show-object-format') == 'sha1', 'unsupported object format')
            # Do not walk partial clones: missing trees might trigger a fetch
            # on older Git versions despite GIT_NO_LAZY_FETCH.
            partial = git(repo, 'config', '--get-regexp', r'^(extensions\.partialclone|remote\..*\.promisor)$', check=False)
            require(partial.returncode == 1, 'partial clone or config check failed')
            symbolic = git(repo, 'symbolic-ref', '--quiet', 'refs/remotes/origin/HEAD', check=False)
            if symbolic.returncode == 0:
                ref = symbolic.stdout.decode().strip()
                require(ref.startswith('refs/remotes/origin/'), 'invalid default ref')
            else:
                refs = ['refs/remotes/origin/'+b for b in ('main', 'master')
                        if git(repo, 'show-ref', '--verify', '--quiet', 'refs/remotes/origin/'+b, check=False).returncode == 0]
                require(len(refs) == 1, 'ambiguous default ref')
                ref = refs[0]
            base = gittext(repo, 'rev-parse', ref)
            require(re.fullmatch('[0-9a-f]{40}', base) is not None, 'invalid cached commit')
            rows = zero(git(repo, 'ls-tree', '-r', '-z', base).stdout)
            pending = []
            for row in rows:
                meta, path = row.split('\t', 1)
                mode, kind, obj = meta.split()
                if kind == 'blob' and mode in ('100644', '100755') and obj in by_blob and safe_path(path):
                    pending.append((obj, {'repo': identity, 'commit': base, 'path': path}))
            for obj, match in pending:
                for item in by_blob[obj]:
                    item['matches'].append(match)
            scanned.append({'repo': identity, 'commit': base})
        except (Blocked, OSError, UnicodeError, ValueError) as exc:
            skipped.append({'repo': repo.name, 'reason': str(exc) if isinstance(exc, Blocked) else 'local tree unavailable'})
    by_hash = {}
    for item in candidates:
        by_hash.setdefault(item['sha256'], []).append(item['path'])
    for item in candidates:
        item['same_loose_content'] = [p for p in by_hash[item['sha256']] if p != item['path']]
        item['status'] = 'CACHED_GIT_MATCH' if item['matches'] else 'OWNERSHIP_REVIEW'
        item.pop('blob')
    report = {'status': 'LOOSE_PLAN_ONLY', 'repos_scanned': scanned,
              'repos_skipped': skipped, 'source_bytes': total,
              'candidates': candidates, 'held': held,
              'remote_verified': False, 'files_deleted': False, 'uploads': 0}
    if not emit:
        return report
    print(json.dumps(report, indent=2))
    return 0


# Proposed ownership of reviewable source only. No destructive repair, credential
# setup, reports, or running service files are automatically selected.
IMPORT_OWNERS = {
    'aift-discover.sh': 'AIFT-OS',
    'aift-federation-audit.sh': 'AIFT-OS',
    'aift-healthcheck.sh': 'AIFT-OS',
    'aift-sync-all.sh': 'AIFT-OS',
    'aift-v21-sync.sh': 'AIFT-OS',
    'aift-v21-verify.sh': 'AIFT-OS',
    'install-aift-aliases.sh': 'AIFT-OS',
    'install-aift-cli.sh': 'AIFT-OS',
    'install-aift-federation-command.sh': 'AIFT-OS',
    'upgrade-aift-cli.sh': 'AIFT-OS',
    'aift-tools/aift-repo-review.sh': 'AIFT-OS',
    'aift-ci-runner-v3.sh': 'AIFT-Forge',
    'aift-ci-termux.sh': 'AIFT-Forge',
    'aift-bootstrap.sh': 'AIFT-Genesis',
    'bootstrap_aift_genesis.sh': 'AIFT-Genesis',
    'setup-aetherion-tools.sh': 'AIFT-Runtime',
    'aift-tools/aift-storage-review.sh': 'VPS',
    'aift-tools/aift-storage-audit.sh': 'VPS',
    'wire-aift-federation-metadata.sh': '.github',
    'aift-pages-auto.sh': 'www.aifreedomtrust.com',
    'setup-federation-pages-termux.sh': 'www.aifreedomtrust.com',
}


def ownership_batch(root, selected):
    """Plan new archive paths, not replacement or activation of operational code."""
    audit = loose_plan(root, emit=False)
    by_path = {x['path']: x for x in audit['candidates']}
    scanned = {x['repo']: x['commit'] for x in audit['repos_scanned']}
    proposals = []
    for item in audit['candidates']:
        owner = IMPORT_OWNERS.get(item['path'])
        status = 'CACHED_GIT_MATCH' if item['matches'] else (
            'PROPOSED' if owner else 'MANUAL_REVIEW')
        proposals.append({'source': item['path'], 'sha256': item['sha256'],
                          'bytes': item['bytes'], 'owner': owner, 'status': status})
    require(len(selected) == len(set(selected)), 'duplicate selection')
    require(len(selected) <= COUNT_LIMIT, 'too many selections')
    if selected:
        require(not audit['repos_skipped'], 'incomplete duplicate inventory')
    groups = {}
    seen = set()
    total = 0
    for name in sorted(selected):
        require(name in IMPORT_OWNERS and name in by_path, 'unmapped or held source: '+name)
        item = by_path[name]
        require(not item['matches'], 'cached canonical copy exists: '+name)
        require(not item['same_loose_content'], 'ambiguous loose duplicate: '+name)
        raw, _ = read_candidate(Path.home(), name)
        require(sha(raw) == item['sha256'] and len(raw) == item['bytes'], 'source changed')
        source_scan(name, raw)
        require(blob_id(raw) not in seen, 'duplicate source content')
        seen.add(blob_id(raw))
        total += len(raw)
        require(total <= LIMIT, 'source batch limit exceeded')
        owner = IMPORT_OWNERS[name]
        identity = OWNER+'/'+owner
        require(identity in scanned, 'owner repository not audited')
        repo = root/owner
        require(not repo.is_symlink() and repo.is_dir(), 'unsafe owner workspace')
        if identity not in groups:
            info = repo_plan(repo)
            require(not info.get('blocked') and info['repo'] == identity and info['base'] == scanned[identity], 'owner checkout requires reconciliation')
            groups[identity] = {k: info[k] for k in ('repo', 'base', 'branch', 'local_head')}
            groups[identity]['files'] = []
        group = groups[identity]
        target = 'scripts/termux-imports/'+Path(name).name
        require(safe_path(target), 'unsafe import target')
        require(base_entry(repo, group['base'], target) is None, 'destination already tracked')
        require(base_entry(repo, group['local_head'], target) is None, 'destination exists in local history')
        base_parents(repo, group['base'], target)
        require(not os.path.lexists(repo/target), 'destination exists locally')
        require(all(x['path'] != target for x in group['files']), 'destination collision')
        group['files'].append({'path': target, 'source': name, 'sha256': sha(raw),
                               'blob': blob_id(raw), 'bytes': len(raw), 'mode': '100644'})
    plan = {'version': 1, 'kind': 'ownership', 'root': str(root.resolve()),
            'groups': list(groups.values()), 'bytes': total, 'files': len(selected)}
    return plan, proposals, audit['held']


def ownership_plan(root, selected):
    plan, proposals, held = ownership_batch(root, selected)
    print(json.dumps({'status': 'OWNERSHIP_PLAN_ONLY', 'proposals': proposals,
                      'held': held, 'batch': plan, 'approval_sha256': sha(canonical(plan)),
                      'uploads': 0, 'files_deleted': False}, indent=2))
    return 0


def guard_import_prs(group):
    """Reject overlapping pending sync proposals; bounded metadata requests."""
    repo = group['repo']
    fingerprint = sha(canonical({'base': group['base'], 'files': group['files']}))[:24]
    branch = 'aift/termux-sync-'+fingerprint
    paths = {item['path'] for item in group['files']}
    blobs = {item['blob'] for item in group['files']}
    prs = repo_api(repo, 'pulls?state=open&per_page=100')
    require(isinstance(prs, list) and len(prs) < 100, 'open PR inventory exceeds budget')
    pending = [p for p in prs if p['head']['ref'].startswith('aift/termux-sync-')
               and p['head']['ref'] != branch]
    require(len(pending) <= 12, 'pending sync PR budget exceeded')
    for pr in pending:
        files = repo_api(repo, 'pulls/'+str(pr['number'])+'/files?per_page=100')
        require(isinstance(files, list) and len(files) < 100, 'pending PR file budget exceeded')
        require(not any(f['filename'] in paths or f.get('sha') in blobs for f in files),
                'overlap with existing sync proposal; reconcile first')


def ownership_publish(root, selected, approval):
    require(bool(selected), 'select explicit reviewed sources')
    plan, _, _ = ownership_batch(root, selected)
    require(sha(canonical(plan)) == approval, 'approval mismatch; review fresh plan')
    prepared = []
    for group in plan['groups']:
        entries = []
        for item in group['files']:
            raw, _ = read_candidate(Path.home(), item['source'])
            require(sha(raw) == item['sha256'] and len(raw) == item['bytes'], 'source changed after approval')
            entries.append((item, raw))
        prepared.append((group, entries))
    # Validate all bases before any upload. publish_group rechecks each base.
    for group, _ in prepared:
        remote_base(group)
        guard_import_prs(group)
    results = []
    for group, entries in prepared:
        try:
            result = publish_group(group, entries)
        except (Blocked, KeyError, ValueError, OSError, subprocess.SubprocessError) as exc:
            result = {'repo': group['repo'], 'status': 'HELD',
                      'reason': str(exc) if isinstance(exc, Blocked) else type(exc).__name__}
        results.append(result)
    partial = any(x['status'] == 'HELD' for x in results)
    print(json.dumps({'status': 'PARTIAL' if partial else 'PUBLISHED', 'results': results,
                      'source_bytes_reviewed': plan['bytes'], 'files_deleted': False,
                      'local_checkout_modified': False, 'main_modified': False}, indent=2))
    return 2 if partial else 0


def inbound_plan(root, live=False):
    """Inspect local state and optionally query remote refs; never fetch objects."""
    require(root.is_dir() and not root.is_symlink(), 'unsafe workspace')
    results = []
    for repo in sorted(root.iterdir()):
        if repo.is_symlink() or not repo.is_dir() or not (repo/'.git').exists():
            continue
        item = {'repo': repo.name}
        try:
            require(gittext(repo, 'rev-parse', '--show-toplevel') == str(repo.resolve()), 'not canonical checkout')
            identity = remote_identity(gittext(repo, 'remote', 'get-url', 'origin'))
            require(identity is not None and identity.split('/')[1].lower() == repo.name.lower(), 'origin mismatch')
            partial = git(repo, 'config', '--get-regexp', r'^(extensions\.partialclone|remote\..*\.promisor)$', check=False)
            require(partial.returncode == 1, 'partial clone or config check failed')
            info = repo_plan(repo)
            require('base' in info and 'branch' in info and 'local_head' in info, 'missing cached default branch')
            head, cached = info['local_head'], info['base']
            dirty = bool(git(repo, 'status', '--porcelain', '--untracked-files=normal', '-z').stdout)
            target = cached
            if live:
                meta = api('repos/'+identity)
                require(meta['full_name'].lower() == identity.lower() and meta['default_branch'] == info['branch'] and not meta.get('archived'), 'remote identity or branch changed')
                target = repo_api(identity, 'git/ref/heads/'+urllib.parse.quote(info['branch'], safe='/'))['object']['sha']
                require(re.fullmatch('[0-9a-f]{40}', target) is not None, 'invalid remote commit')
            item.update(repo=identity, local_head=head, cached_head=cached, target=target, dirty=dirty)
            if dirty or info.get('blocked') and 'local history diverged or behind' not in info['blocked']:
                status = 'HOLD_LOCAL_WORK'
            elif target == head:
                status = 'CURRENT' if live else 'CACHED_CURRENT'
            elif git(repo, 'cat-file', '-e', target+'^{commit}', check=False).returncode != 0:
                status = 'HOLD_OBJECTS_NOT_LOCAL'
            elif git(repo, 'merge-base', '--is-ancestor', head, target, check=False).returncode == 0:
                status = 'FAST_FORWARD_CANDIDATE'
            else:
                status = 'HOLD_DIVERGENCE_OR_AHEAD'
            item['status'] = status
        except (Blocked, KeyError, OSError, ValueError, subprocess.SubprocessError) as exc:
            item.update(status='HELD', reason=str(exc) if isinstance(exc, Blocked) else type(exc).__name__)
        results.append(item)
    print(json.dumps({'status': 'INBOUND_PLAN_ONLY', 'live_refs_requested': live,
                      'repositories': results, 'objects_fetched': False,
                      'local_checkout_modified': False}, indent=2))
    return 0


def v24_main():
    parser=argparse.ArgumentParser(description='AIFT V24 bounded incremental source publication (no automatic merges or pulls).')
    subs=parser.add_subparsers(dest='command',required=True)
    p=subs.add_parser('plan');p.add_argument('--root',type=Path,default=Path.home()/'AIFT-Federation/repos');p.add_argument('--repo');p.add_argument('--path',action='append',help='Select exact path; requires --repo')
    p=subs.add_parser('loose-plan');p.add_argument('--root',type=Path,default=Path.home()/'AIFT-Federation/repos')
    for command in ('ownership-plan', 'ownership-publish'):
        p=subs.add_parser(command);p.add_argument('--root',type=Path,default=Path.home()/'AIFT-Federation/repos');p.add_argument('--select',action='append',default=[])
        if command == 'ownership-publish': p.add_argument('approval_sha256')
    p=subs.add_parser('inbound-plan');p.add_argument('--root',type=Path,default=Path.home()/'AIFT-Federation/repos');p.add_argument('--live',action='store_true')
    p=subs.add_parser('publish');p.add_argument('approval_sha256')
    p=subs.add_parser('commissioning');p.add_argument('--reviewed',action='store_true')
    args=parser.parse_args()
    if args.command=='loose-plan':
        return loose_plan(args.root)
    if args.command=='ownership-plan':
        return ownership_plan(args.root,args.select)
    if args.command=='inbound-plan':
        return inbound_plan(args.root,args.live)
    if args.command=='commissioning':
        sys.argv=[sys.argv[0]]+(['--reviewed'] if args.reviewed else [])
        return main()
    path=plan_path(); lock=path.with_suffix('.lock')
    fd=os.open(lock,os.O_RDWR|os.O_CREAT|getattr(os,'O_NOFOLLOW',0),0o600)
    with os.fdopen(fd,'w') as stream:
        fcntl.flock(stream,fcntl.LOCK_EX|fcntl.LOCK_NB)
        if args.command=='plan':
            require(not args.path or args.repo,'--path requires --repo')
            write_plan(args.root.resolve(),args.repo,args.path);return 0
        if args.command=='ownership-publish':
            return ownership_publish(args.root,args.select,args.approval_sha256)
        return publish_plan(args.approval_sha256)

if __name__=='__main__':
    try: sys.exit(v24_main())
    except (Blocked,OSError,ValueError,KeyError,subprocess.SubprocessError,SyntaxError) as exc:
        print('BLOCKED:',str(exc) if isinstance(exc,Blocked) else type(exc).__name__,file=sys.stderr);sys.exit(2)
