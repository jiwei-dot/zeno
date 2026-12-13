#!/usr/bin/env bash
set -euo pipefail

export DISPLAY=:0
export HOME=/home/ubuntu
export USER=ubuntu

# Clean stale X and Chrome locks after container commit/restore
sudo rm -f /tmp/.X0-lock /tmp/.X11-unix/X0 /workspace/.chrome/Singleton* /home/ubuntu/.config/google-chrome/Singleton*
sudo chown -R ubuntu:ubuntu /workspace /home/ubuntu/.config /home/ubuntu/Desktop 2>/dev/null || true

# Configure clean Yaru-dark XFCE4 appearance on first boot
mkdir -p /home/ubuntu/.config/xfce4/xfconf/xfce-perchannel-xml /home/ubuntu/.config/xfce4/terminal /home/ubuntu/Desktop

cat > /home/ubuntu/.config/xfce4/xfconf/xfce-perchannel-xml/xsettings.xml <<'EOF'
<?xml version="1.0" encoding="UTF-8"?>
<channel name="xsettings" version="1.0">
  <property name="Net" type="empty">
    <property name="ThemeName" type="string" value="Yaru-dark"/>
    <property name="IconThemeName" type="string" value="Yaru"/>
  </property>
</channel>
EOF

cat > /home/ubuntu/.config/xfce4/xfconf/xfce-perchannel-xml/xfwm4.xml <<'EOF'
<?xml version="1.0" encoding="UTF-8"?>
<channel name="xfwm4" version="1.0">
  <property name="general" type="empty">
    <property name="theme" type="string" value="Yaru-dark"/>
    <property name="title_font" type="string" value="Sans Bold 10"/>
  </property>
</channel>
EOF

cat > /home/ubuntu/.config/xfce4/xfconf/xfce-perchannel-xml/xfce4-desktop.xml <<'EOF'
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
EOF

cat > /home/ubuntu/.config/xfce4/terminal/terminalrc <<'EOF'
[Configuration]
ColorForeground=#e2e8f0
ColorBackground=#0b1220
ColorCursor=#38bdf8
FontName=Monospace 10
MiscMenubarDefault=FALSE
EOF

# Desktop shortcuts like a real Ubuntu cloud computer
cat > /home/ubuntu/Desktop/google-chrome.desktop <<'EOF'
[Desktop Entry]
Version=1.0
Type=Application
Name=Google Chrome
Exec=google-chrome --no-sandbox --test-type --disable-dev-shm-usage --disable-gpu --no-first-run --disable-features=Translate --user-data-dir=/workspace/.chrome --remote-debugging-port=9222
Icon=google-chrome
Terminal=false
EOF

cat > /home/ubuntu/Desktop/terminal.desktop <<'EOF'
[Desktop Entry]
Version=1.0
Type=Application
Name=Terminal
Exec=xfce4-terminal --working-directory=/workspace
Icon=utilities-terminal
Terminal=false
EOF

cat > /home/ubuntu/Desktop/workspace.desktop <<'EOF'
[Desktop Entry]
Version=1.0
Type=Application
Name=Workspace
Exec=thunar /workspace
Icon=folder
Terminal=false
EOF
chmod +x /home/ubuntu/Desktop/*.desktop

# Start virtual display
Xvfb :0 -screen 0 1280x800x24 -ac +extension RANDR >/tmp/xvfb.log 2>&1 &
for _ in $(seq 1 30); do
  if [ -S /tmp/.X11-unix/X0 ]; then
    break
  fi
  sleep 0.1
done

# Start full Ubuntu XFCE4 desktop session with D-Bus
dbus-launch --exit-with-session startxfce4 >/tmp/xfce4.log 2>&1 &
sleep 1.5

# Start VNC server on :5900
x11vnc -display :0 -forever -shared -nopw -rfbport 5900 -noxdamage >/tmp/x11vnc.log 2>&1 &

exec /usr/local/bin/guest-agent -addr :18080 -workspace /workspace -display :0
