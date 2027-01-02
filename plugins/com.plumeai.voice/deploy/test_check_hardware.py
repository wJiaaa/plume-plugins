#!/usr/bin/env python3
"""check_hardware.py 全平台硬件准入与硬性拒绝自动化单元测试（纯标准库 unittest）。"""

from __future__ import annotations

import io
import json
import unittest
from contextlib import redirect_stdout
from unittest import mock

import check_hardware as hw


class TestCheckHardware(unittest.TestCase):
    # -------------------- 通用磁盘硬线 --------------------

    def test_reject_low_disk_even_with_flagship_gpu(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="linux",
            arch="x86_64",
            cpu_brand="AMD EPYC",
            ram_gb=128.0,
            disk_free_gb=12.4,
            gpus=[hw.GPUInfo(vendor="nvidia", name="NVIDIA RTX 5090", vram_gb=32.0)],
        )
        res = hw.evaluate_hardware(snap)
        self.assertFalse(res.eligible)
        self.assertEqual(res.exit_code, hw.EXIT_REJECTED)
        self.assertEqual(res.tier, "rejected")
        self.assertIn("20 GB", res.reason_zh)

    # -------------------- macOS 全场景 --------------------

    def test_macos_intel_rejected(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="darwin",
            arch="x86_64",
            cpu_brand="Intel(R) Core(TM) i9-9880H",
            ram_gb=32.0,
            disk_free_gb=200.0,
        )
        res = hw.evaluate_hardware(snap)
        self.assertFalse(res.eligible)
        self.assertEqual(res.exit_code, 2)
        self.assertEqual(res.tier, "rejected")
        self.assertIn("Intel Mac", res.tier_label_zh)

    def test_macos_apple_silicon_8gb_rejected(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="darwin",
            arch="arm64",
            cpu_brand="Apple M3",
            ram_gb=8.0,
            disk_free_gb=120.0,
            gpus=[hw.GPUInfo(vendor="apple", name="Apple M3", vram_gb=8.0)],
        )
        res = hw.evaluate_hardware(snap)
        self.assertFalse(res.eligible)
        self.assertEqual(res.exit_code, 2)
        self.assertEqual(res.tier, "rejected")

    def test_macos_m4_8gb_rejected(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="darwin",
            arch="arm64",
            cpu_brand="Apple M4",
            ram_gb=8.0,
            disk_free_gb=120.0,
        )
        res = hw.evaluate_hardware(snap)
        self.assertFalse(res.eligible)
        self.assertEqual(res.exit_code, 2)

    def test_macos_m1_base_16gb_rejected(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="darwin",
            arch="arm64",
            cpu_brand="Apple M1",
            ram_gb=16.0,
            disk_free_gb=150.0,
        )
        res = hw.evaluate_hardware(snap)
        self.assertFalse(res.eligible)
        self.assertEqual(res.exit_code, 2)
        self.assertIn("M4", res.reason_zh)

    def test_macos_m2_base_16gb_rejected(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="darwin",
            arch="arm64",
            cpu_brand="Apple M2",
            ram_gb=16.0,
            disk_free_gb=150.0,
        )
        res = hw.evaluate_hardware(snap)
        self.assertFalse(res.eligible)
        self.assertEqual(res.exit_code, 2)

    def test_macos_m3_base_16gb_rejected(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="darwin",
            arch="arm64",
            cpu_brand="Apple M3",
            ram_gb=16.0,
            disk_free_gb=150.0,
        )
        res = hw.evaluate_hardware(snap)
        self.assertFalse(res.eligible)
        self.assertEqual(res.exit_code, 2)

    def test_macos_m4_16gb_light_hybrid(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="darwin",
            arch="arm64",
            cpu_brand="Apple M4",
            ram_gb=16.0,
            disk_free_gb=150.0,
        )
        res = hw.evaluate_hardware(snap)
        self.assertTrue(res.eligible)
        self.assertEqual(res.exit_code, 0)
        self.assertEqual(res.tier, "light_hybrid")
        self.assertEqual(res.recommended_profile["device"], "mps")

    def test_macos_m4_24gb_standard(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="darwin",
            arch="arm64",
            cpu_brand="Apple M4",
            ram_gb=24.0,
            disk_free_gb=180.0,
        )
        res = hw.evaluate_hardware(snap)
        self.assertTrue(res.eligible)
        self.assertEqual(res.exit_code, 0)
        self.assertEqual(res.tier, "standard")

    def test_macos_m2_pro_32gb_standard(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="darwin",
            arch="arm64",
            cpu_brand="Apple M2 Pro",
            ram_gb=32.0,
            disk_free_gb=200.0,
        )
        res = hw.evaluate_hardware(snap)
        self.assertTrue(res.eligible)
        self.assertEqual(res.exit_code, 0)
        self.assertEqual(res.tier, "standard")

    def test_macos_m4_max_64gb_flagship(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="darwin",
            arch="arm64",
            cpu_brand="Apple M4 Max",
            ram_gb=64.0,
            disk_free_gb=500.0,
        )
        res = hw.evaluate_hardware(snap)
        self.assertTrue(res.eligible)
        self.assertEqual(res.exit_code, 0)
        self.assertEqual(res.tier, "flagship")

    def test_macos_m3_ultra_128gb_flagship(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="darwin",
            arch="arm64",
            cpu_brand="Apple M3 Ultra",
            ram_gb=128.0,
            disk_free_gb=800.0,
        )
        res = hw.evaluate_hardware(snap)
        self.assertTrue(res.eligible)
        self.assertEqual(res.exit_code, 0)
        self.assertEqual(res.tier, "flagship")

    # -------------------- Windows 全场景 --------------------

    def test_windows_cpu_only_rejected(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="windows",
            arch="x86_64",
            cpu_brand="Intel Core i7-13700H",
            ram_gb=32.0,
            disk_free_gb=300.0,
            gpus=[],
        )
        res = hw.evaluate_hardware(snap)
        self.assertFalse(res.eligible)
        self.assertEqual(res.exit_code, 2)
        self.assertEqual(res.tier, "rejected")

    def test_windows_intel_igpu_rejected(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="windows",
            arch="x86_64",
            cpu_brand="Intel Core Ultra 7",
            ram_gb=32.0,
            disk_free_gb=300.0,
            gpus=[hw.GPUInfo(vendor="intel", name="Intel(R) Iris(R) Xe Graphics", vram_gb=1.0)],
        )
        res = hw.evaluate_hardware(snap)
        self.assertFalse(res.eligible)
        self.assertEqual(res.exit_code, 2)

    def test_windows_amd_gpu_rejected(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="windows",
            arch="x86_64",
            cpu_brand="AMD Ryzen 9 7950X",
            ram_gb=64.0,
            disk_free_gb=500.0,
            gpus=[hw.GPUInfo(vendor="amd", name="AMD Radeon RX 7900 XTX", vram_gb=24.0)],
        )
        res = hw.evaluate_hardware(snap)
        self.assertFalse(res.eligible)
        self.assertEqual(res.exit_code, 2)

    def test_windows_nvidia_6gb_rejected(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="windows",
            arch="x86_64",
            cpu_brand="Intel Core i5-12400F",
            ram_gb=16.0,
            disk_free_gb=200.0,
            gpus=[hw.GPUInfo(vendor="nvidia", name="NVIDIA GeForce RTX 3050 Laptop GPU", vram_gb=6.0)],
        )
        res = hw.evaluate_hardware(snap)
        self.assertFalse(res.eligible)
        self.assertEqual(res.exit_code, 2)

    def test_windows_nvidia_8gb_light_hybrid(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="windows",
            arch="x86_64",
            cpu_brand="Intel Core i7-12700H",
            ram_gb=32.0,
            disk_free_gb=200.0,
            gpus=[hw.GPUInfo(vendor="nvidia", name="NVIDIA GeForce RTX 4060", vram_gb=8.0)],
            has_wsl2=True,
        )
        res = hw.evaluate_hardware(snap)
        self.assertTrue(res.eligible)
        self.assertEqual(res.exit_code, 0)
        self.assertEqual(res.tier, "light_hybrid")
        self.assertTrue(any("WSL2" in s for s in res.next_steps_zh))

    def test_windows_nvidia_16gb_standard(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="windows",
            arch="x86_64",
            cpu_brand="AMD Ryzen 7 7800X3D",
            ram_gb=32.0,
            disk_free_gb=400.0,
            gpus=[hw.GPUInfo(vendor="nvidia", name="NVIDIA GeForce RTX 4060 Ti", vram_gb=16.0)],
        )
        res = hw.evaluate_hardware(snap)
        self.assertTrue(res.eligible)
        self.assertEqual(res.exit_code, 0)
        self.assertEqual(res.tier, "standard")

    def test_windows_nvidia_48gb_flagship(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="windows",
            arch="x86_64",
            cpu_brand="AMD Threadripper",
            ram_gb=128.0,
            disk_free_gb=1000.0,
            gpus=[hw.GPUInfo(vendor="nvidia", name="NVIDIA RTX 6000 Ada", vram_gb=48.0)],
        )
        res = hw.evaluate_hardware(snap)
        self.assertTrue(res.eligible)
        self.assertEqual(res.exit_code, 0)
        self.assertEqual(res.tier, "flagship")

    # -------------------- Linux 全场景 --------------------

    def test_linux_cpu_only_rejected(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="linux",
            arch="x86_64",
            cpu_brand="Intel Xeon Platinum",
            ram_gb=64.0,
            disk_free_gb=200.0,
            gpus=[],
        )
        res = hw.evaluate_hardware(snap)
        self.assertFalse(res.eligible)
        self.assertEqual(res.exit_code, 2)

    def test_linux_nvidia_6gb_rejected(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="linux",
            arch="x86_64",
            ram_gb=32.0,
            disk_free_gb=100.0,
            gpus=[hw.GPUInfo(vendor="nvidia", name="NVIDIA GTX 1660", vram_gb=6.0)],
        )
        res = hw.evaluate_hardware(snap)
        self.assertFalse(res.eligible)
        self.assertEqual(res.exit_code, 2)

    def test_linux_nvidia_12gb_light_hybrid(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="linux",
            arch="x86_64",
            ram_gb=32.0,
            disk_free_gb=100.0,
            gpus=[hw.GPUInfo(vendor="nvidia", name="NVIDIA RTX 3060", vram_gb=12.0)],
        )
        res = hw.evaluate_hardware(snap)
        self.assertTrue(res.eligible)
        self.assertEqual(res.exit_code, 0)
        self.assertEqual(res.tier, "light_hybrid")

    def test_linux_nvidia_24gb_standard_with_docker(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="linux",
            arch="x86_64",
            ram_gb=64.0,
            disk_free_gb=500.0,
            gpus=[hw.GPUInfo(vendor="nvidia", name="NVIDIA RTX 4090", vram_gb=24.0)],
            has_docker=True,
            has_nvidia_container_toolkit=True,
        )
        res = hw.evaluate_hardware(snap)
        self.assertTrue(res.eligible)
        self.assertEqual(res.exit_code, 0)
        self.assertEqual(res.tier, "standard")
        self.assertTrue(any("docker compose" in s for s in res.next_steps_zh))

    def test_linux_nvidia_96gb_flagship(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="linux",
            arch="x86_64",
            ram_gb=256.0,
            disk_free_gb=800.0,
            gpus=[hw.GPUInfo(vendor="nvidia", name="NVIDIA RTX PRO 6000", vram_gb=96.0)],
        )
        res = hw.evaluate_hardware(snap)
        self.assertTrue(res.eligible)
        self.assertEqual(res.exit_code, 0)
        self.assertEqual(res.tier, "flagship")

    def test_linux_amd_rocm_12gb_rejected(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="linux",
            arch="x86_64",
            ram_gb=32.0,
            disk_free_gb=200.0,
            has_rocm_device=True,
            gpus=[hw.GPUInfo(vendor="amd", name="AMD RX 6700 XT", vram_gb=12.0)],
        )
        res = hw.evaluate_hardware(snap)
        self.assertFalse(res.eligible)
        self.assertEqual(res.exit_code, 2)

    def test_linux_amd_rocm_24gb_experimental(self) -> None:
        snap = hw.HardwareSnapshot(
            os_name="linux",
            arch="x86_64",
            ram_gb=64.0,
            disk_free_gb=300.0,
            has_rocm_device=True,
            gpus=[hw.GPUInfo(vendor="amd", name="AMD RX 7900 XTX", vram_gb=24.0)],
        )
        res = hw.evaluate_hardware(snap)
        self.assertTrue(res.eligible)
        self.assertEqual(res.exit_code, 0)
        self.assertEqual(res.tier, "experimental_rocm")

    # -------------------- CLI JSON 与输出测试 --------------------

    def test_cli_json_exit_code_and_schema(self) -> None:
        fake_snap = hw.HardwareSnapshot(
            os_name="windows",
            arch="x86_64",
            cpu_brand="Intel Core i5",
            ram_gb=16.0,
            disk_free_gb=100.0,
            gpus=[],
        )
        buf = io.StringIO()
        with mock.patch.object(hw, "detect_hardware", return_value=fake_snap):
            with redirect_stdout(buf):
                rc = hw.main(["--json"])
        self.assertEqual(rc, 2)
        payload = json.loads(buf.getvalue())
        self.assertFalse(payload["eligible"])
        self.assertEqual(payload["exit_code"], 2)
        self.assertEqual(payload["tier"], "rejected")
        self.assertIn("hardware", payload)

    def test_cli_text_report_en_and_zh(self) -> None:
        fake_snap = hw.HardwareSnapshot(
            os_name="darwin",
            arch="arm64",
            cpu_brand="Apple M4 Max",
            ram_gb=64.0,
            disk_free_gb=300.0,
            gpus=[hw.GPUInfo(vendor="apple", name="Apple M4 Max", vram_gb=64.0)],
        )
        for lang, marker in [("zh", "通过"), ("en", "PASS")]:
            buf = io.StringIO()
            with mock.patch.object(hw, "detect_hardware", return_value=fake_snap):
                with redirect_stdout(buf):
                    rc = hw.main(["--lang", lang])
            self.assertEqual(rc, 0)
            self.assertIn(marker, buf.getvalue())


if __name__ == "__main__":
    unittest.main()
