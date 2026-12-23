#!/bin/sh
set -e

if [ -d /run/systemd/system ]; then
  systemctl daemon-reload
  systemctl try-restart kapi.service # only restarts a running service, after an upgrade
fi
