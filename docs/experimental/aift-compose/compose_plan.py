"""Offline desired-state planner; never downloads or executes modules."""
import re

def plan(desired, installed):
    order, visiting, done = [], set(), set()
    def visit(name):
        if name in visiting: raise ValueError('dependency cycle: '+name)
        if name in done: return
        if name not in desired: raise ValueError('missing dependency: '+name)
        m=desired[name]
        if not re.fullmatch(r'sha256:[0-9a-f]{64}',m.get('digest','')): raise ValueError('invalid digest: '+name)
        visiting.add(name)
        for dep, digest in sorted(m.get('requires',{}).items()):
            visit(dep)
            if desired[dep]['digest'] != digest: raise ValueError('incompatible dependency: '+dep)
        visiting.remove(name); done.add(name); order.append(name)
    for name in sorted(desired): visit(name)
    return {'stage':[n for n in order if installed.get(n)!=desired[n]['digest']], 'unchanged':[n for n in order if installed.get(n)==desired[n]['digest']], 'unmanaged':sorted(set(installed)-set(desired))}
