import unittest
from compose_plan import plan
A='sha256:'+'a'*64; B='sha256:'+'b'*64; C='sha256:'+'c'*64
class Tests(unittest.TestCase):
 def test_independent_update(self):
  self.assertEqual(plan({'aetherion':{'digest':A},'booksmith':{'digest':C,'requires':{'aetherion':A}}},{'aetherion':A,'booksmith':B}),{'stage':['booksmith'],'unchanged':['aetherion'],'unmanaged':[]})
 def test_order(self):
  self.assertEqual(plan({'a':{'digest':A,'requires':{'z':B}},'z':{'digest':B}}, {})['stage'],['z','a'])
 def test_missing(self):
  with self.assertRaises(ValueError): plan({'a':{'digest':A,'requires':{'z':B}}},{})
 def test_incompatible(self):
  with self.assertRaises(ValueError): plan({'a':{'digest':A,'requires':{'z':B}},'z':{'digest':C}}, {})
 def test_cycle(self):
  with self.assertRaises(ValueError): plan({'a':{'digest':A,'requires':{'a':A}}},{})
 def test_digest(self):
  with self.assertRaises(ValueError): plan({'a':{'digest':'latest'}},{})
 def test_no_removal(self):
  self.assertEqual(plan({}, {'a':A})['unmanaged'],['a'])
if __name__=='__main__': unittest.main()
