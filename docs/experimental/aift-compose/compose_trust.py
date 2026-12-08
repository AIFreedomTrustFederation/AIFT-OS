"""Offline trusted registry transaction; no process activation or production keys."""
import fcntl, json, os, time
from pathlib import Path
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey
from compose_stage import atomic_write, reconcile

def canonical(obj):
    return json.dumps(obj, sort_keys=True, separators=(',', ':'), allow_nan=False).encode()

def verify(manifest, signature, public_key, now):
    Ed25519PublicKey.from_public_bytes(public_key).verify(signature, canonical(manifest))
    if set(manifest) != {'schema','sequence','expires','modules'} or manifest['schema'] != 'aift.compose.v1':
        raise ValueError('invalid manifest schema')
    if type(manifest['sequence']) is not int or manifest['sequence'] < 1:
        raise ValueError('invalid sequence')
    if type(manifest['expires']) is not int or manifest['expires'] <= now:
        raise ValueError('expired manifest')
    if not isinstance(manifest['modules'],dict): raise ValueError('invalid modules')

def durable(path, obj):
    atomic_write(path, canonical(obj))
    fd=os.open(path.parent,os.O_RDONLY|os.O_DIRECTORY)
    try: os.fsync(fd)
    finally: os.close(fd)

def read(path, default):
    return json.loads(path.read_text()) if path.exists() else default

def recover(root):
    journal=root/'pending.json'; state=root/'trusted.json'
    pending=read(journal,None)
    if pending is None: return
    committed=read(state,{'sequence':0,'active':{}})
    durable(root/'active.json',committed['active'])
    durable(journal,None)

def apply(root, manifest, signature, public_key, fetch, health, now=None):
    root=Path(root); root.mkdir(parents=True,exist_ok=True)
    with (root/'transaction.lock').open('a+b') as lock:
        fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
        recover(root)
        verify(manifest,signature,public_key,int(time.time()) if now is None else now)
        state=root/'trusted.json'; journal=root/'pending.json'
        old=read(state,{'sequence':0,'active':{}})
        if manifest['sequence'] <= old['sequence']: raise ValueError('replayed sequence')
        if read(root/'active.json',{}) != old['active']: raise ValueError('untrusted existing registry')
        durable(journal,{'sequence':manifest['sequence']})
        try:
            result=reconcile(root,manifest['modules'],fetch,health)
            durable(state,{'sequence':manifest['sequence'],'active':read(root/'active.json',{})})
        finally:
            recover(root)
        return result
