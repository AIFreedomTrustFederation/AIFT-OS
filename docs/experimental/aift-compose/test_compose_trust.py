import tempfile, unittest, json, fcntl
from pathlib import Path
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey
from cryptography.exceptions import InvalidSignature
from compose_trust import apply, canonical, durable
from compose_stage import digest
class TrustTests(unittest.TestCase):
    def setUp(self):
        self.tmp=tempfile.TemporaryDirectory(); self.addCleanup(self.tmp.cleanup)
        self.root=Path(self.tmp.name); self.key=Ed25519PrivateKey.generate()
        self.pub=self.key.public_key().public_bytes_raw()
        self.m={'schema':'aift.compose.v1','sequence':1,'expires':100,'modules':{'booksmith':{'digest':digest(b'book')}}}
    def run_apply(self, health=lambda *a:True, sig=None):
        return apply(self.root,self.m,sig if sig is not None else self.key.sign(canonical(self.m)),self.pub,lambda *a:b'book',health,now=10)
    def test_valid(self): self.assertEqual(self.run_apply()['stage'],['booksmith'])
    def test_tamper(self):
        sig=self.key.sign(canonical(self.m)); self.m['sequence']=2
        with self.assertRaises(InvalidSignature): self.run_apply(sig=sig)
    def test_expired(self):
        self.m['expires']=10
        with self.assertRaises(ValueError): self.run_apply()
    def test_replay(self):
        self.run_apply()
        with self.assertRaises(ValueError): self.run_apply()
    def test_lock(self):
        with (self.root/'transaction.lock').open('a+b') as f:
            fcntl.flock(f,fcntl.LOCK_EX)
            with self.assertRaises(BlockingIOError): self.run_apply()
    def test_health_failure(self):
        with self.assertRaises(RuntimeError): self.run_apply(health=lambda *a:False)
        self.assertEqual(json.loads((self.root/'active.json').read_text()),{})
        self.run_apply()
    def test_recovery(self):
        self.run_apply(); old=json.loads((self.root/'active.json').read_text())
        durable(self.root/'pending.json',{'sequence':2}); durable(self.root/'active.json',{})
        self.m['sequence']=2; self.run_apply()
        self.assertEqual(json.loads((self.root/'active.json').read_text()),old)
    def test_wrong_key(self):
        with self.assertRaises(InvalidSignature): self.run_apply(sig=Ed25519PrivateKey.generate().sign(canonical(self.m)))
