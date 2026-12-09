import importlib.util, unittest, tempfile, os, subprocess, json, base64, pathlib
from unittest.mock import patch
spec=importlib.util.spec_from_file_location('sync',pathlib.Path(__file__).resolve().parents[1] / 'scripts/aift-sync.py'); s=importlib.util.module_from_spec(spec); spec.loader.exec_module(s)
class Fake:
 def __init__(self, group, entries):
  self.group=group; self.entries=entries; self.prs=[]; self.refs=[]; self.writes=[]; self.moved=False; self.pending=[]; self.pending_files=[]; self.commit='a'*40
 def api(self, endpoint, method='GET',payload=None,paginate=False):
  if method!='GET': self.writes.append(endpoint)
  if endpoint=='repos/'+self.group['repo']: return {'full_name':self.group['repo'],'default_branch':'main'}
  path=endpoint.split(self.group['repo']+'/',1)[1]
  if path.startswith('pulls?state=open'): return self.prs+self.pending
  if path.startswith('pulls/'): return self.pending_files
  if path.startswith('pulls?'): return self.prs
  if path=='git/ref/heads/main': return {'object':{'sha':'f'*40 if self.moved else self.group['base']}}
  if path=='git/commits/'+self.group['base']: return {'tree':{'sha':'b'*40}}
  if path=='git/commits/'+self.commit: return {'parents':[{'sha':self.group['base']}]}
  if path.startswith('compare/'): return {'total_commits':1,'files':[{'filename':i['path']} for i,_ in self.entries]}
  if path.startswith('git/matching-refs/'): return self.refs
  if path=='git/blobs': return {'sha':s.blob_id(base64.b64decode(payload['content']))}
  if path=='git/trees': return {'sha':'c'*40}
  if path=='git/commits': return {'sha':self.commit}
  if path.startswith('contents/'):
   name=path[len('contents/'):].split('?')[0]; i,b=next((i,b) for i,b in self.entries if i['path']==name)
   return {'type':'file','encoding':'base64','sha':i['blob'],'content':base64.b64encode(b).decode()}
  if path=='git/refs': self.refs=[{'ref':payload['ref'],'object':{'sha':self.commit}}]; return self.refs[0]
  if path=='pulls':
   p={'draft':True,'head':{'sha':self.commit,'ref':payload['head'],'repo':{'full_name':self.group['repo']}},'base':{'ref':'main'},'html_url':'https://example.invalid/pr','state':'open'}; self.prs=[p]; return p
  raise AssertionError((path,method))
class Tests(unittest.TestCase):
 def setUp(self):
  raw=b'print(1)\n'; item={'path':'src.py','sha256':s.sha(raw),'blob':s.blob_id(raw),'bytes':len(raw),'mode':'100644'}; self.entries=[(item,raw)]; self.group={'repo':s.OWNER+'/Example','base':'d'*40,'branch':'main','files':[item]}; self.fake=Fake(self.group,self.entries); self.old=s.api;s.api=self.fake.api
 def tearDown(self): s.api=self.old
 def test_publish_and_retry(self):
  r=s.publish_group(self.group,self.entries); self.assertEqual(r['status'],'DRAFT_PUBLISHED'); self.fake.writes=[]; r=s.publish_group(self.group,self.entries); self.assertEqual(r['status'],'ALREADY_PUBLISHED'); self.assertFalse(self.fake.writes)
 def test_remote_moved(self):
  self.fake.moved=True
  with self.assertRaises(s.Blocked): s.publish_group(self.group,self.entries)
  self.assertFalse(self.fake.writes)
 def test_resume_branch(self):
  s.publish_group(self.group,self.entries); self.fake.prs=[];self.fake.writes=[];r=s.publish_group(self.group,self.entries);self.assertEqual(r['status'],'DRAFT_PUBLISHED');self.assertEqual(self.fake.writes,['repos/'+self.group['repo']+'/pulls'])
 def test_readback_mismatch(self):
  original=self.fake.api
  def broken(endpoint,method='GET',payload=None,paginate=False):
   r=original(endpoint,method,payload,paginate)
   if '/contents/' in endpoint:r['content']='YmFk'
   return r
  s.api=broken
  with self.assertRaises(s.Blocked): s.publish_group(self.group,self.entries)
  self.assertFalse(self.fake.refs)
 def test_duplicate_review_never_deletes_even_after_replacement(self):
  with tempfile.TemporaryDirectory() as d:
   root=pathlib.Path(d); path=root/'copy.sh'; path.write_bytes(b'original')
   self.assertTrue(s.preserve_if_identical(path,b'original'))
   def replaced(_path):
    replacement=root/'replacement'; replacement.write_bytes(b'new file')
    os.replace(replacement,path)
    return b'original'
   with patch.object(s,'read_regular',side_effect=replaced):
    self.assertTrue(s.preserve_if_identical(path,b'original'))
   self.assertEqual(path.read_bytes(),b'new file')
 def test_overlap_blocks_before_upload(self):
  self.fake.pending=[{'number':2,'head':{'ref':'aift/termux-sync-other'}}]
  self.fake.pending_files=[{'filename':'src.py'}]
  with self.assertRaises(s.Blocked): s.publish_group(self.group,self.entries)
  self.assertFalse(self.fake.writes)
 def test_overlap_on_resume_preserves_existing_branch(self):
  s.publish_group(self.group,self.entries)
  self.fake.prs=[]; self.fake.writes=[]
  self.fake.pending=[{'number':2,'head':{'ref':'aift/termux-sync-other'}}]
  self.fake.pending_files=[{'filename':'src.py'}]
  with self.assertRaises(s.Blocked): s.publish_group(self.group,self.entries)
  self.assertFalse(self.fake.writes)
  self.assertTrue(self.fake.refs)
 def test_general_plan_checks_overlap_before_publication(self):
  with tempfile.TemporaryDirectory() as d:
   root=pathlib.Path(d).resolve(); checkout=root/'Example'; checkout.mkdir()
   group={**self.group,'root':str(checkout),'local_head':self.group['base']}
   plan={'version':1,'root':str(root),'files':1,'bytes':self.entries[0][0]['bytes'],'repos':[group]}
   file=root/'plan.json'; file.write_text(json.dumps(plan))
   self.fake.pending=[{'number':2,'head':{'ref':'aift/termux-sync-other'}}]
   self.fake.pending_files=[{'filename':'src.py'}]
   with patch.object(s,'plan_path',return_value=file), patch.object(s,'repo_plan',return_value=group), patch.object(s,'read_candidate',return_value=(self.entries[0][1],None)), self.assertRaises(s.Blocked):
    s.publish_plan(s.sha(s.canonical(plan)))
   self.assertFalse(self.fake.writes)
 def test_secret_and_limits(self):
  with tempfile.TemporaryDirectory() as d:
   root=pathlib.Path(d); p=root/'a.py'; p.write_text('TOKEN = "ghp_'+'x'*40+'"')
   with self.assertRaises(s.Blocked):s.read_candidate(root,'a.py')
   p.write_bytes(b'x'*(s.FILE_LIMIT+1))
   with self.assertRaises(s.Blocked):s.read_candidate(root,'a.py')
 def test_path_exclusions(self):
  for name in ('../a.py','.env','.ENV','node_modules/a.js','models/a.txt','secrets/a.py','.github/workflows/a.yml','package-lock.json','a.gguf','a.sqlite3','security.md'):
   self.assertFalse(s.safe_path(name),name)
  self.assertTrue(s.safe_path('scripts/aift-sync.py'))
 def test_identity(self):
  self.assertEqual(s.remote_identity('git@github.com:'+s.OWNER+'/Example.git'),s.OWNER+'/Example');self.assertIsNone(s.remote_identity('https://github.com/Other/Example.git'))
if __name__=='__main__':unittest.main(verbosity=2)
