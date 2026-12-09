#!/bin/sh
# Starts the virtual screen and its web view, then the given command.
set -eu
rm -f /tmp/.X99-lock
Xvfb :99 -screen 0 1280x900x24 -nolisten tcp &
sleep 1
openbox &
# The screen as VNC, inside the container only; noVNC turns it into a web page on 6080.
x11vnc -display :99 -forever -shared -nopw -localhost -quiet -bg -o /tmp/x11vnc.log
websockify --web /usr/share/novnc 6080 localhost:5900 >/tmp/novnc.log 2>&1 &
exec "$@"
