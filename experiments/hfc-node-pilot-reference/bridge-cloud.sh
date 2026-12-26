#!/usr/bin/env bash
export PATH="$HOME/.local/bin:$PATH"
export RCLONE_CONFIG="$HOME/.aift/federation-bridge/private/cloud-rclone.conf"
exec bash "$HOME/.local/bin/aift-bridge-accept" "$@"
