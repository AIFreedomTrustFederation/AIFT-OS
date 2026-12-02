# Trusted evidence keys (public only)

One `<host-id>.pem` Ed25519 **public** key per enrolled AIFT Federation
Automation worker host. The file name is the host id the worker reports as
`AIFT_WORKER_ID`. Receipts earn completion credit only when their signed
evidence verifies against the key enrolled for the producing worker and an
independent verifier (a different host id) checks it.

- Add a host (operator only; engines never generate, hold or enroll keys):
  generate the private key on that host with
  `python3 -B -m federation_automation.hostkey generate`, then
  `... hostkey enroll`, and open a PR that adds only the public file.
- Revoke: remove the file through a PR. Rotate: replace it through a PR.
- Never commit a private key. The loader refuses any file containing
  `PRIVATE KEY`.

No host is enrolled yet.
