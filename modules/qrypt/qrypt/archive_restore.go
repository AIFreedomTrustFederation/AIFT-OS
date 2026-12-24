package qrypt

import (
 "crypto/mlkem"
 "crypto/sha512"
 "encoding/hex"
 "errors"
 "fmt"
 "io"
)

type ArchiveChunkSource func(address string) (SignedObject,error)

// RestoreArchive writes only to a caller-owned private staging destination.
// The caller must discard staging on any error and publish only after success.
// This function does not authorize or atomically commit external state.
func RestoreArchive(dst io.Writer, recipient *mlkem.DecapsulationKey768, signed SignedArchiveManifest, publicKey, suite, signer, context, expectedAddress string, maxBytes int64, source ArchiveChunkSource) error {
 if dst==nil || recipient==nil || source==nil || expectedAddress=="" || maxBytes<0 || maxBytes>MaxArchiveSize {return errors.New("invalid restore parameters")}
 if err:=VerifyArchiveManifest(signed,publicKey,suite,signer,context);err!=nil{return err}
 address,err:=ArchiveManifestAddress(signed)
 if err!=nil{return err}
 if address!=expectedAddress{return errors.New("archive address mismatch")}
 m:=signed.Manifest
 if m.Size>maxBytes{return errors.New("archive exceeds restore budget")}
 digest:=sha512.New384()
 var total int64
 for _,chunk:=range m.Chunks {
  object,err:=source(chunk.Address)
  if err!=nil{return fmt.Errorf("retrieve chunk %d: %w",chunk.Index,err)}
  plain,err:=OpenObject(recipient,object,publicKey,signer,suite,ArchiveChunkContext(context,m.ArchiveID,chunk.Index),chunk.Address)
  if err!=nil{return fmt.Errorf("open chunk %d: %w",chunk.Index,err)}
  if len(plain)!=chunk.Size {clear(plain);return errors.New("restored chunk size mismatch")}
  digest.Write(plain)
  n,err:=dst.Write(plain)
  clear(plain)
  if err!=nil{return err}
  if n!=chunk.Size{return io.ErrShortWrite}
  total+=int64(n)
 }
 if total!=m.Size || hex.EncodeToString(digest.Sum(nil))!=m.Digest{return errors.New("restored archive digest mismatch")}
 return nil
}
