import tempfile, unittest, json
from pathlib import Path
from compose_stage import reconcile,digest
class StageTests(unittest.TestCase):
 def setUp(self):
  self.tmp=tempfile.TemporaryDirectory(); self.addCleanup(self.tmp.cleanup); self.root=Path(self.tmp.name); self.calls=[]
  self.data={'a':b'model','b':b'book','c':b'new book'}
  self.a=digest(self.data['a']); self.b=digest(self.data['b']); self.c=digest(self.data['c'])
 def fetch(self,n,p):
  self.calls.append(n); return next(v for v in self.data.values() if digest(v)==p)
 def desired(self,p): return {'aetherion':{'digest':self.a},'booksmith':{'digest':p,'requires':{'aetherion':self.a}}}
 def run_update(self,p,health=lambda *args:True): return reconcile(self.root,self.desired(p),self.fetch,health)
 def test_incremental(self):
  self.run_update(self.b); self.calls.clear(); self.assertEqual(self.run_update(self.c)['stage'],['booksmith']); self.assertEqual(self.calls,['booksmith'])
 def test_failure_preserves_state(self):
  self.run_update(self.b); before=(self.root/'active.json').read_bytes()
  with self.assertRaises(RuntimeError): self.run_update(self.c,lambda *args:False)
  self.assertEqual((self.root/'active.json').read_bytes(),before)
 def test_corrupt_download(self):
  with self.assertRaises(ValueError): reconcile(self.root,self.desired(self.b),lambda *args:b'wrong',lambda *args:True)
  self.assertFalse((self.root/'active.json').exists())
 def test_cache_reuse(self):
  self.run_update(self.b); self.run_update(self.c); self.calls.clear(); self.run_update(self.b); self.assertEqual(self.calls,[])
 def test_noop(self):
  self.run_update(self.b); self.calls.clear(); self.assertEqual(self.run_update(self.b)['stage'],[]); self.assertEqual(self.calls,[])
 def test_corrupt_cache(self):
  self.run_update(self.b); self.run_update(self.c); (self.root/'cache'/self.b[7:]).write_bytes(b'bad')
  with self.assertRaises(ValueError): self.run_update(self.b)
  self.assertEqual(json.loads((self.root/'active.json').read_text())['booksmith'],self.c)
