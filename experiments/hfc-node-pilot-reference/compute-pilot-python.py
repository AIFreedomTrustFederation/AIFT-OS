import os
import sys
import json
import time
import uuid
import base64
import hashlib
import shutil
import pathlib
import tempfile
import subprocess
import fcntl

HOME = pathlib.Path.home()
STATE = HOME / ".aift/federation-compute"
IDENTITY = HOME / ".aift/federation-identity"

CLOUD = shutil.which("cloudshell") is not None
NODE = "cloud" if CLOUD else "termux"
PEER = "termux" if CLOUD else "cloud"

ROOT = "aift-bridge:AIFT-Federation-Bridge/compute-pilot-v1"
KEY = IDENTITY / "private.pem"

FINGERPRINTS = {
    "termux": os.environ.get("AIFT_TERMUX_FINGERPRINT", ""),
    "cloud": os.environ.get("AIFT_CLOUD_FINGERPRINT", "")
}

if CLOUD:
    os.environ["RCLONE_CONFIG"] = str(
        HOME / ".aift/federation-bridge/private/cloud-rclone.conf"
    )

os.umask(0o077)
STATE.mkdir(parents=True, exist_ok=True)

def log(value):
    print(value, flush=True)

def run(*args):
    return subprocess.check_output(
        args,
        stderr=subprocess.DEVNULL,
        timeout=90
    )

def require(condition, status):
    if not condition:
        raise RuntimeError(status)

def canonical(value):
    return json.dumps(
        value,
        sort_keys=True,
        separators=(",", ":")
    ).encode()

def digest(value):
    return hashlib.sha256(value).hexdigest()

def atomic(path, data):
    with tempfile.NamedTemporaryFile(
        dir=path.parent,
        delete=False
    ) as handle:
        handle.write(data)
        temp = handle.name
    os.replace(temp, path)

def remote_read(path):
    data = run(
        "rclone", "cat", "--count", "16385", path
    )
    require(len(data) <= 16384, "REMOTE_OBJECT_TOO_LARGE")
    return data

def publish(path, data):
    with tempfile.TemporaryDirectory(dir=STATE) as temp:
        file = pathlib.Path(temp) / "object.json"
        file.write_bytes(data)

        run(
            "rclone", "copyto", "--immutable",
            "--checksum", "--retries", "1",
            str(file), path
        )

    require(
        remote_read(path) == data,
        "REMOTE_READBACK_MISMATCH"
    )

def sign(body):
    with tempfile.TemporaryDirectory(dir=STATE) as temp:
        file = pathlib.Path(temp) / "body"
        file.write_bytes(canonical(body))

        signature = run(
            "openssl", "pkeyutl",
            "-sign", "-rawin",
            "-inkey", str(KEY),
            "-in", str(file)
        )

    return canonical({
        "body": body,
        "signature": base64.b64encode(signature).decode()
    })

def verify(data, public):
    envelope = json.loads(data)

    require(
        set(envelope) == {"body", "signature"},
        "INVALID_ENVELOPE"
    )

    signature = base64.b64decode(
        envelope["signature"], validate=True
    )

    require(len(signature) == 64, "INVALID_SIGNATURE_LENGTH")

    with tempfile.TemporaryDirectory(dir=STATE) as temp:
        folder = pathlib.Path(temp)

        body = folder / "body"
        sig = folder / "signature"
        pub = folder / "public.pem"

        body.write_bytes(canonical(envelope["body"]))
        sig.write_bytes(signature)
        pub.write_bytes(public)

        run(
            "openssl", "pkeyutl",
            "-verify", "-rawin", "-pubin",
            "-inkey", str(pub),
            "-in", str(body),
            "-sigfile", str(sig)
        )

    return envelope["body"]

def trusted_peer():
    pin = (
        IDENTITY / f"trusted-{PEER}.sha256"
    ).read_text().strip()

    require(
        pin == FINGERPRINTS[PEER],
        "PEER_TRUST_PIN_MISMATCH"
    )

    public = remote_read(
        f"aift-bridge:AIFT-Federation-Bridge/"
        f"identity-v1/{PEER}/public.pem"
    )

    with tempfile.TemporaryDirectory(dir=STATE) as temp:
        pub = pathlib.Path(temp) / "public.pem"
        pub.write_bytes(public)

        der = run(
            "openssl", "pkey", "-pubin",
            "-in", str(pub), "-outform", "DER"
        )

    require(digest(der) == pin, "PEER_FINGERPRINT_MISMATCH")

    log("PEER_IDENTITY=TRUSTED")
    return public

def computation(job_id):
    value = ("AIFT-HFC-005:" + job_id).encode()

    for _ in range(100000):
        value = hashlib.sha256(value).digest()

    return value.hex()

def validate_request(body):
    require(
        set(body) == {
            "protocol", "sender", "receiver",
            "job_id", "task", "issued", "expires"
        },
        "INVALID_REQUEST_FIELDS"
    )

    require(
        body["protocol"] == "AIFT-COMPUTE-V1"
        and body["sender"] == "termux"
        and body["receiver"] == "cloud"
        and body["task"] == "SHA256-100000",
        "TASK_NOT_AUTHORIZED"
    )

    job = body["job_id"]

    require(
        uuid.UUID(job).hex == job,
        "INVALID_JOB_ID"
    )

    require(
        type(body["issued"]) is int
        and type(body["expires"]) is int,
        "INVALID_TIME_FIELDS"
    )

    require(
        body["expires"] - body["issued"] == 7200,
        "INVALID_TASK_LIFETIME"
    )

    now = int(time.time())

    require(
        body["issued"] - 60 <= now <= body["expires"],
        "TASK_EXPIRED_OR_NOT_YET_VALID"
    )

def main():
    log("NODE=" + NODE)
    log("PRIVATE_KEY_EXPORT=DISABLED")
    log("ARBITRARY_REMOTE_EXECUTION=DISABLED")
    log("PAID_RESOURCE_PROVISIONING=DISABLED")
    log("SWAP_CHANGES=DISABLED")

    local = run(
        "openssl", "pkey",
        "-in", str(KEY),
        "-pubout", "-outform", "DER"
    )

    require(
        digest(local) == FINGERPRINTS[NODE],
        "LOCAL_IDENTITY_MISMATCH"
    )

    log("LOCAL_IDENTITY_CONTINUITY=PASS")

    public = trusted_peer()
    pending = STATE / "pending.json"

    if not CLOUD:
        if not pending.exists():
            now = int(time.time())

            body = {
                "protocol": "AIFT-COMPUTE-V1",
                "sender": "termux",
                "receiver": "cloud",
                "job_id": uuid.uuid4().hex,
                "task": "SHA256-100000",
                "issued": now,
                "expires": now + 7200
            }

            atomic(pending, sign(body))

        request = pending.read_bytes()
        body = json.loads(request)["body"]
        job = body["job_id"]

        log("JOB_ID=" + job)

        try:
            result = remote_read(
                f"{ROOT}/results/{job}.json"
            )
        except subprocess.CalledProcessError:
            validate_request(body)

            publish(
                f"{ROOT}/requests/{job}.json",
                request
            )

            log("SIGNED_TASK_PUBLICATION=PASS")
            log("STATUS=AWAITING_CLOUD_EXECUTION")
            return

        response = verify(result, public)

        expected = {
            "protocol": "AIFT-COMPUTE-RESULT-V1",
            "sender": "cloud",
            "receiver": "termux",
            "job_id": job,
            "request_sha256": digest(request),
            "result": computation(job)
        }

        require(response == expected, "RESULT_MISMATCH")

        log("CLOUD_RESULT_SIGNATURE=PASS")
        log("REQUEST_RESULT_BINDING=PASS")
        log("INDEPENDENT_COMPUTATION=PASS")
        log("STATUS=DISTRIBUTED_COMPUTE_PASS")
        return

    listing = run(
        "rclone", "lsf",
        "--files-only", "--max-depth", "1",
        f"{ROOT}/requests"
    ).decode().splitlines()

    require(len(listing) <= 32, "PILOT_QUEUE_LIMIT_EXCEEDED")

    for name in sorted(listing):
        if not name.endswith(".json"):
            continue

        job = name[:-5]

        try:
            if uuid.UUID(job).hex != job:
                continue

            request = remote_read(
                f"{ROOT}/requests/{name}"
            )

            body = verify(request, public)
            validate_request(body)

            require(body["job_id"] == job, "JOB_ID_MISMATCH")

        except Exception:
            log("INVALID_OR_EXPIRED_REQUEST_SKIPPED")
            continue

        log("TERMUX_TASK_SIGNATURE=PASS")
        log("TASK_AUTHORIZATION=PASS")
        log("TASK_EXPIRATION_CHECK=PASS")
        log("JOB_ID=" + job)

        cached = STATE / f"{job}.result"
        claim = STATE / f"{job}.claim"

        if cached.exists():
            response = cached.read_bytes()
            log("DUPLICATE_EXECUTION_PREVENTED")

        else:
            require(
                not claim.exists(),
                "PREVIOUS_EXECUTION_INTERRUPTED"
            )

            with claim.open("xb") as handle:
                handle.write(digest(request).encode())
                handle.flush()
                os.fsync(handle.fileno())

            output = computation(job)

            response = sign({
                "protocol": "AIFT-COMPUTE-RESULT-V1",
                "sender": "cloud",
                "receiver": "termux",
                "job_id": job,
                "request_sha256": digest(request),
                "result": output
            })

            atomic(cached, response)

            log("COMPUTATION=PASS")
            log("RESULT_SIGNATURE=CREATED")

        publish(
            f"{ROOT}/results/{job}.json",
            response
        )

        log("RESULT_PUBLICATION=PASS")
        log("STATUS=CLOUD_COMPUTATION_COMPLETE")
        return

    log("STATUS=NO_VALID_TASK_AVAILABLE")

try:
    with (STATE / "compute.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        main()

except Exception as error:
    if isinstance(error, RuntimeError):
        log("FAILURE=" + str(error))
    else:
        log("FAILURE_TYPE=" + type(error).__name__)

    sys.exit(1)
