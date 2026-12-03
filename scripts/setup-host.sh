#!/usr/bin/env bash
set -euo pipefail

echo "[1/3] Installing QEMU/KVM and image tools (requires sudo)..."
sudo apt-get update
sudo apt-get install -y qemu-system-x86 qemu-utils cloud-image-utils

echo "[2/3] Adding current user ($USER) to kvm group..."
sudo usermod -aG kvm "$USER"

echo "[3/3] Enabling KSM (Kernel Samepage Merging) if available..."
if [ -w /sys/kernel/mm/ksm/run ]; then
  echo 1 | sudo tee /sys/kernel/mm/ksm/run >/dev/null
  echo 100 | sudo tee /sys/kernel/mm/ksm/sleep_millisecs >/dev/null
elif [ -e /sys/kernel/mm/ksm/run ]; then
  echo 1 | sudo tee /sys/kernel/mm/ksm/run >/dev/null
fi

echo "Done! Note: restart your shell/WSL session so kvm group membership takes effect."
