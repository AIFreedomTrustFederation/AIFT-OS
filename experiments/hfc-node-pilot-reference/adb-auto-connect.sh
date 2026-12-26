#!/data/data/com.termux/files/usr/bin/bash

set -u

adb start-server

if timeout 5 adb shell id 2>/dev/null; then
    echo "ADB already connected."
    exit 0
fi

if ! command -v python >/dev/null; then
    echo "Python is unavailable."
    exit 1
fi

python <<'PY'
import socket
import subprocess
import concurrent.futures
from pathlib import Path

host = "127.0.0.1"
saved = Path.home() / ".adb-last-port"

def connect(port):
    target = f"{host}:{port}"
    try:
        subprocess.run(
            ["adb", "connect", target],
            capture_output=True, timeout=5
        )
        result = subprocess.run(
            ["adb", "-s", target, "shell", "id"],
            capture_output=True, text=True, timeout=5
        )
        if result.returncode == 0 and "uid=2000(shell)" in result.stdout:
            saved.write_text(str(port))
            print("ADB_CONNECTED=" + target)
            print(result.stdout.strip())
            return True
    except subprocess.TimeoutExpired:
        pass
    return False

if saved.exists():
    try:
        if connect(int(saved.read_text().strip())):
            raise SystemExit(0)
    except ValueError:
        pass

def probe(port):
    try:
        with socket.create_connection((host, port), timeout=0.08):
            return port
    except OSError:
        return None

print("Discovering local debugging port...")

for start in range(32768, 61000, 512):
    with concurrent.futures.ThreadPoolExecutor(max_workers=16) as pool:
        ports = list(pool.map(
            probe, range(start, min(start + 512, 61000))
        ))

    for port in filter(None, ports):
        print(f"Testing local port {port}")
        if connect(port):
            raise SystemExit(0)

print("Automatic discovery unsuccessful.")
print("Check that wireless debugging remains enabled.")
raise SystemExit(1)
PY

