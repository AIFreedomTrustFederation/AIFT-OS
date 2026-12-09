"""Offline content-addressed staging and atomic state activation prototype.
No executable loading, network access, signature trust or production deployment.
Single-writer caller required. Health callback must be side-effect free.
"""
import hashlib, json, os, tempfile
from pathlib import Path
from compose_plan import plan

def digest(data):
    return 'sha256:'+hashlib.sha256(data).hexdigest()

def atomic_write(path, data):
    path=Path(path)
    fd,tmp=tempfile.mkstemp(dir=path.parent)
    try:
        with os.fdopen(fd,'wb') as f:
            f.write(data); f.flush(); os.fsync(f.fileno())
        os.replace(tmp,path)
    finally:
        if os.path.exists(tmp): os.unlink(tmp)

def reconcile(root, desired, fetch, health):
    root=Path(root); root.mkdir(parents=True,exist_ok=True)
    cache=root/'cache'; cache.mkdir(exist_ok=True)
    state=root/'active.json'
    installed=json.loads(state.read_text()) if state.exists() else {}
    p=plan(desired,installed)
    candidate=dict(installed)
    for name in p['stage']:
        pin=desired[name]['digest']; path=cache/pin.split(':')[1]
        data=path.read_bytes() if path.exists() else fetch(name,pin)
        if digest(data)!=pin: raise ValueError('package digest mismatch: '+name)
        if not path.exists(): atomic_write(path,data)
        candidate[name]=pin
        if not health(name,path,dict(candidate)): raise RuntimeError('health rejected: '+name)
    if p['stage']:
        atomic_write(state,json.dumps(candidate,sort_keys=True,separators=(',',':')).encode())
    return p
