package qrypt
import("bytes";"crypto/mlkem";"errors";"io";"testing")
type shortArchiveWriter struct{}
func(shortArchiveWriter) Write(p []byte)(int,error){return len(p)-1,nil}
func TestArchiveRestore(t *testing.T){
 const suite="ML-DSA-87"
 const signer="agent:test"
 const ctx="eternalnow:test"
 priv,pub:=testKeys(t,suite)
 key,e:=mlkem.GenerateKey768();if e!=nil{t.Fatal(e)}
 wrong,e:=mlkem.GenerateKey768();if e!=nil{t.Fatal(e)}
 data:=bytes.Repeat([]byte{0x42},ArchiveChunkSize+17)
 objects:=map[string]SignedObject{}
 m,e:=SealArchive(bytes.NewReader(data),key.EncapsulationKey(),priv,signer,suite,ctx,func(a string,o SignedObject)error{objects[a]=o;return nil});if e!=nil{t.Fatal(e)}
 addr,e:=ArchiveManifestAddress(m);if e!=nil{t.Fatal(e)}
 source:=func(a string)(SignedObject,error){o,ok:=objects[a];if !ok{return o,errors.New("missing")};return o,nil}
 restore:=func(w io.Writer,k *mlkem.DecapsulationKey768,manifest SignedArchiveManifest,a,c string,budget int64,s ArchiveChunkSource)error{return RestoreArchive(w,k,manifest,pub,suite,signer,c,a,budget,s)}
 var out bytes.Buffer
 if e=restore(&out,key,m,addr,ctx,int64(len(data)),source);e!=nil||!bytes.Equal(out.Bytes(),data){t.Fatal("round trip",e)}
 t.Run("wrong recipient",func(t *testing.T){if restore(io.Discard,wrong,m,addr,ctx,int64(len(data)),source)==nil{t.Fatal("accepted")}})
 t.Run("wrong address",func(t *testing.T){if restore(io.Discard,key,m,"wrong",ctx,int64(len(data)),source)==nil{t.Fatal("accepted")}})
 t.Run("wrong context",func(t *testing.T){if restore(io.Discard,key,m,addr,"wrong",int64(len(data)),source)==nil{t.Fatal("accepted")}})
 t.Run("budget",func(t *testing.T){if restore(io.Discard,key,m,addr,ctx,1,source)==nil{t.Fatal("accepted")}})
 t.Run("short write",func(t *testing.T){if !errors.Is(restore(shortArchiveWriter{},key,m,addr,ctx,int64(len(data)),source),io.ErrShortWrite){t.Fatal("expected short write")}})
 t.Run("missing final chunk",func(t *testing.T){var staged bytes.Buffer;err:=restore(&staged,key,m,addr,ctx,int64(len(data)),func(a string)(SignedObject,error){if a==m.Manifest.Chunks[1].Address{return SignedObject{},errors.New("missing")};return source(a)});if err==nil||staged.Len()!=ArchiveChunkSize{t.Fatal("expected partial staging and failure",err)}})
 t.Run("substituted chunk",func(t *testing.T){if restore(io.Discard,key,m,addr,ctx,int64(len(data)),func(string)(SignedObject,error){return source(m.Manifest.Chunks[1].Address)})==nil{t.Fatal("accepted")}})
 t.Run("modified manifest",func(t *testing.T){bad:=m;bad.Manifest.Digest="00"+bad.Manifest.Digest[2:];if bad.Manifest.Digest==m.Manifest.Digest{bad.Manifest.Digest="11"+bad.Manifest.Digest[2:]};if restore(io.Discard,key,bad,addr,ctx,int64(len(data)),source)==nil{t.Fatal("accepted")}})
}
