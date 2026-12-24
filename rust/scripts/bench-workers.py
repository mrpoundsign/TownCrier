#!/usr/bin/env python3
"""Head-to-head E2E benchmark: towncrier-worker-go vs towncrier-worker-rs."""
import concurrent.futures
import json
import os
import socket
import subprocess
import sys
import tempfile
import time
import urllib.request

FIXTURES = os.path.expanduser("~/.cache/towncrier-rust-fixtures")
RUST_BIN = os.path.expanduser("~/.cache/towncrier-rust-target/release/towncrier-worker-rs")
GO_BIN = os.path.join(FIXTURES, "towncrier-worker-go")
TOKEN = "bench-secret-token-12345"


def free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def read_rss_kb(pid: int):
    rss = hwm = 0
    try:
        with open(f"/proc/{pid}/status") as f:
            for line in f:
                if line.startswith("VmRSS:"):
                    rss = int(line.split()[1])
                elif line.startswith("VmHWM:"):
                    hwm = int(line.split()[1])
    except FileNotFoundError:
        pass
    return rss, hwm


def bench_worker(label: str, bin_path: str):
    if not os.path.exists(bin_path):
        return {"label": label, "error": f"missing binary {bin_path}"}
    size_bytes = os.path.getsize(bin_path)
    port = free_port()
    with tempfile.TemporaryDirectory() as tmp:
        cfg_path = os.path.join(tmp, "worker.json")
        cmd = [
            bin_path,
            "--config", cfg_path,
            "--listen", f"127.0.0.1:{port}",
            "--discovery-port", "0",
            "--token", TOKEN,
            "--disable-stt",
            "--disable-translate",
        ]
        url_health = f"http://127.0.0.1:{port}/v1/health"
        url_info = f"http://127.0.0.1:{port}/v1/info"
        t0 = time.perf_counter()
        proc = subprocess.Popen(cmd, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        try:
            startup_ms = None
            deadline = t0 + 15.0
            while time.perf_counter() < deadline:
                if proc.poll() is not None:
                    raise RuntimeError(f"{label} exited early with code {proc.returncode}")
                try:
                    req = urllib.request.Request(url_health)
                    req.add_header("Authorization", f"Bearer {TOKEN}")
                    with urllib.request.urlopen(req, timeout=0.5) as resp:
                        if resp.status == 200:
                            startup_ms = (time.perf_counter() - t0) * 1000.0
                            break
                except Exception:
                    time.sleep(0.005)
            if startup_ms is None:
                raise RuntimeError(f"{label} failed to become ready in 15s")

            time.sleep(0.25)
            idle_rss_kb, idle_hwm_kb = read_rss_kb(proc.pid)

            def hit_endpoint(url: str, auth: bool = False):
                req = urllib.request.Request(url)
                if auth:
                    req.add_header("Authorization", f"Bearer {TOKEN}")
                ts = time.perf_counter()
                with urllib.request.urlopen(req, timeout=2.0) as r:
                    _ = r.read()
                    assert r.status == 200
                return (time.perf_counter() - ts) * 1000.0

            # Warmup
            for _ in range(50):
                hit_endpoint(url_health, auth=True)
                hit_endpoint(url_info, auth=True)

            def run_load(url: str, total: int, workers: int, auth: bool):
                latencies = []
                t_start = time.perf_counter()
                with concurrent.futures.ThreadPoolExecutor(max_workers=workers) as ex:
                    futs = [ex.submit(hit_endpoint, url, auth) for _ in range(total)]
                    for fu in futs:
                        latencies.append(fu.result())
                elapsed = time.perf_counter() - t_start
                latencies.sort()
                return {
                    "rps": round(total / elapsed, 1),
                    "p50_ms": round(latencies[int(0.50 * len(latencies))], 3),
                    "p99_ms": round(latencies[int(0.99 * len(latencies))], 3),
                }

            health_res = run_load(url_health, 1000, 16, True)
            info_res = run_load(url_info, 1000, 16, True)
            peak_rss_kb, peak_hwm_kb = read_rss_kb(proc.pid)

            return {
                "label": label,
                "size_mb": round(size_bytes / (1024 * 1024), 2),
                "cold_startup_ms": round(startup_ms, 2),
                "idle_rss_mb": round(idle_rss_kb / 1024.0, 2),
                "peak_rss_mb": round(max(peak_rss_kb, peak_hwm_kb) / 1024.0, 2),
                "health": health_res,
                "info_auth": info_res,
            }
        finally:
            proc.terminate()
            try:
                proc.wait(timeout=3)
            except subprocess.TimeoutExpired:
                proc.kill()


def main():
    results = [
        bench_worker("towncrier-worker-go", GO_BIN),
        bench_worker("towncrier-worker-rs", RUST_BIN),
    ]
    print(json.dumps(results, indent=2))


if __name__ == "__main__":
    main()
