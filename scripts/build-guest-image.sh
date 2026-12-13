#!/usr/bin/env bash
set -euo pipefail

# Builds a lightweight Ubuntu 24.04 Cloud Image (base.qcow2) with:
# - Real Xorg (:0) on QEMU virtio-vga + XFCE4 + Yaru-dark + Google Chrome
# - guest-agent static Go binary on :18080
#
# Usage: ./scripts/build-guest-image.sh [output_dir]

OUT_DIR="${1:-./data/images}"
mkdir -p "$OUT_DIR"

CLOUD_IMG_URL="${CLOUD_IMG_URL:-https://mirrors.tuna.tsinghua.edu.cn/ubuntu-cloud-images/noble/current/noble-server-cloudimg-amd64.img}"
RAW_IMG="$OUT_DIR/noble-server-cloudimg-amd64.img"
BASE_IMG="$OUT_DIR/base.qcow2"
SEED_ISO="$OUT_DIR/seed.iso"
GUEST_BIN="$OUT_DIR/guest-agent"

echo "[1/4] Building static Linux guest-agent..."
export PATH="/home/jiwei/.local/go/bin:$PATH"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o "$GUEST_BIN" ./cmd/guest-agent

echo "[2/4] Preparing Ubuntu 24.04 cloud base image..."
if [ ! -f "$RAW_IMG" ]; then
  curl -fL "$CLOUD_IMG_URL" -o "$RAW_IMG"
fi
cp "$RAW_IMG" "$BASE_IMG"
qemu-img resize "$BASE_IMG" 16G

echo "[3/4] Generating cloud-init seed ISO..."
B64_BIN=$(base64 -w0 "$GUEST_BIN")
USER_DATA="$OUT_DIR/user-data"
META_DATA="$OUT_DIR/meta-data"

cat > "$META_DATA" <<EOF
instance-id: agent-sandbox-base
local-hostname: agent-box
EOF

cat > "$USER_DATA" <<EOF
#cloud-config
users:
  - name: ubuntu
    sudo: ALL=(ALL) NOPASSWD:ALL
    shell: /bin/bash
    lock_passwd: false
    plain_text_passwd: ubuntu
apt:
  primary:
    - arches: [default]
      uri: http://mirrors.aliyun.com/ubuntu/
package_update: true
packages:
  - xserver-xorg
  - xserver-xorg-video-fbdev
  - xserver-xorg-input-libinput
  - x11-xserver-utils
  - xinit
  - dbus-x11
  - xfce4
  - xfce4-terminal
  - xfdesktop4
  - thunar
  - mousepad
  - yaru-theme-gtk
  - yaru-theme-icon
  - fonts-noto-cjk
  - scrot
  - xdotool
  - libnss3
  - libgbm1
  - libasound2t64
  - xdg-utils
  - curl
  - git
  - python3
  - python3-openpyxl
  - ffmpeg
  - libreoffice-impress
  - libreoffice-calc
write_files:
  - path: /usr/local/bin/guest-agent
    permissions: '0755'
    encoding: b64
    content: ${B64_BIN}
  - path: /home/ubuntu/.config/xfce4/xfconf/xfce-perchannel-xml/xsettings.xml
    content: |
      <?xml version="1.0" encoding="UTF-8"?>
      <channel name="xsettings" version="1.0">
        <property name="Net" type="empty">
          <property name="ThemeName" type="string" value="Yaru-dark"/>
          <property name="IconThemeName" type="string" value="Yaru"/>
        </property>
      </channel>
  - path: /home/ubuntu/.config/xfce4/xfconf/xfce-perchannel-xml/xfwm4.xml
    content: |
      <?xml version="1.0" encoding="UTF-8"?>
      <channel name="xfwm4" version="1.0">
        <property name="general" type="empty">
          <property name="theme" type="string" value="Yaru-dark"/>
          <property name="title_font" type="string" value="Sans Bold 10"/>
        </property>
      </channel>
  - path: /home/ubuntu/.config/xfce4/xfconf/xfce-perchannel-xml/xfce4-desktop.xml
    content: |
      <?xml version="1.0" encoding="UTF-8"?>
      <channel name="xfce4-desktop" version="1.0">
        <property name="backdrop" type="empty">
          <property name="screen0" type="empty">
            <property name="monitorscreen" type="empty">
              <property name="workspace0" type="empty">
                <property name="color-style" type="int" value="1"/>
                <property name="rgba1" type="array">
                  <value type="double" value="0.06"/>
                  <value type="double" value="0.09"/>
                  <value type="double" value="0.17"/>
                  <value type="double" value="1.0"/>
                </property>
                <property name="rgba2" type="array">
                  <value type="double" value="0.14"/>
                  <value type="double" value="0.08"/>
                  <value type="double" value="0.22"/>
                  <value type="double" value="1.0"/>
                </property>
              </property>
            </property>
          </property>
        </property>
      </channel>
  - path: /home/ubuntu/.config/xfce4/terminal/terminalrc
    content: |
      [Configuration]
      ColorForeground=#e2e8f0
      ColorBackground=#0b1220
      ColorCursor=#38bdf8
      FontName=Monospace 10
      MiscMenubarDefault=FALSE
  - path: /home/ubuntu/Desktop/google-chrome.desktop
    permissions: '0755'
    content: |
      [Desktop Entry]
      Version=1.0
      Type=Application
      Name=Google Chrome
      Exec=google-chrome --no-sandbox --test-type --disable-dev-shm-usage --disable-gpu --no-first-run --disable-features=Translate --user-data-dir=/workspace/.chrome --remote-debugging-port=9222
      Icon=google-chrome
      Terminal=false
  - path: /home/ubuntu/Desktop/terminal.desktop
    permissions: '0755'
    content: |
      [Desktop Entry]
      Version=1.0
      Type=Application
      Name=Terminal
      Exec=xfce4-terminal --working-directory=/workspace
      Icon=utilities-terminal
      Terminal=false
  - path: /home/ubuntu/Desktop/workspace.desktop
    permissions: '0755'
    content: |
      [Desktop Entry]
      Version=1.0
      Type=Application
      Name=Workspace
      Exec=thunar /workspace
      Icon=folder
      Terminal=false
  - path: /usr/local/bin/start-desktop.sh
    permissions: '0755'
    content: |
      #!/usr/bin/env bash
      set -e
      export DISPLAY=:0
      export HOME=/home/ubuntu
      rm -f /tmp/.X0-lock /tmp/.X11-unix/X0 /workspace/.chrome/Singleton* /home/ubuntu/.config/google-chrome/Singleton*
      chvt 1 || true
      Xorg :0 -ac -nolisten tcp -noreset vt1 &
      for i in \$(seq 1 40); do
        [ -S /tmp/.X11-unix/X0 ] && break
        sleep 0.25
      done
      xset s off -dpms s noblank 2>/dev/null || true
      xrandr --output Virtual-1 --mode 1280x800 2>/dev/null || true
      exec su - ubuntu -c "DISPLAY=:0 dbus-launch --exit-with-session startxfce4"
  - path: /home/ubuntu/.config/autostart/zeno-display.desktop
    permissions: '0644'
    content: |
      [Desktop Entry]
      Type=Application
      Name=Zeno Display Setup
      Exec=/bin/bash -c "xset s off -dpms s noblank; xrandr --output Virtual-1 --mode 1280x800 || true"
      Hidden=false
      NoDisplay=false
      X-GNOME-Autostart-enabled=true
  - path: /etc/systemd/system/desktop.service
    content: |
      [Unit]
      Description=Ubuntu XFCE4 Desktop on QEMU Display
      After=network.target
      [Service]
      ExecStart=/usr/local/bin/start-desktop.sh
      Restart=always
      [Install]
      WantedBy=multi-user.target
  - path: /etc/systemd/system/guest-agent.service
    content: |
      [Unit]
      Description=Agent Sandbox Guest Daemon
      After=network.target desktop.service
      [Service]
      User=ubuntu
      Environment=DISPLAY=:0
      Environment=HOME=/home/ubuntu
      ExecStart=/usr/local/bin/guest-agent -addr :18080 -workspace /workspace -display :0
      Restart=always
      [Install]
      WantedBy=multi-user.target
  - path: /etc/polkit-1/rules.d/45-allow-colord.rules
    permissions: '0644'
    content: |
      polkit.addRule(function(action, subject) {
        if ((action.id == "org.freedesktop.color-manager.create-device" ||
             action.id == "org.freedesktop.color-manager.create-profile" ||
             action.id == "org.freedesktop.color-manager.delete-device" ||
             action.id == "org.freedesktop.color-manager.delete-profile" ||
             action.id == "org.freedesktop.color-manager.modify-device" ||
             action.id == "org.freedesktop.color-manager.modify-profile") &&
            subject.isInGroup("ubuntu")) {
          return polkit.Result.YES;
        }
      });
runcmd:
  - sed -i 's|archive.ubuntu.com|mirrors.aliyun.com|g; s|security.ubuntu.com|mirrors.aliyun.com|g' /etc/apt/sources.list /etc/apt/sources.list.d/*.sources || true
  - curl -fsSL https://dl.google.com/linux/direct/google-chrome-stable_current_amd64.deb -o /tmp/chrome.deb && apt-get update && apt-get install -y --no-install-recommends /tmp/chrome.deb && rm -f /tmp/chrome.deb
  - mkdir -p /workspace /home/ubuntu/Desktop /home/ubuntu/.config/autostart /home/ubuntu/.config/xfce4/xfconf/xfce-perchannel-xml /home/ubuntu/.config/xfce4/terminal
  - chown -R ubuntu:ubuntu /workspace /home/ubuntu
  - systemctl daemon-reload
  - systemctl disable lightdm.service || true
  - systemctl mask lightdm.service || true
  - systemctl enable desktop.service guest-agent.service
  - poweroff
EOF

cloud-localds "$SEED_ISO" "$USER_DATA" "$META_DATA"

echo "[4/4] First-boot provisioning (installs XFCE4 + Google Chrome and shuts down automatically)..."
qemu-system-x86_64 \
  -enable-kvm -cpu host \
  -m 2048 -smp 2 \
  -drive "file=$BASE_IMG,if=virtio,format=qcow2" \
  -drive "file=$SEED_ISO,media=cdrom" \
  -netdev user,id=net0 -device virtio-net-pci,netdev=net0 \
  -nographic -no-reboot

rm -f "$SEED_ISO" "$USER_DATA" "$META_DATA" "$GUEST_BIN"
echo "Base QEMU image ready at $BASE_IMG"
