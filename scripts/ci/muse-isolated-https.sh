#!/usr/bin/env bash
# go test -exec wrapper for a single hosted test binary. The namespace only
# has loopback. Assign a simulated public address there to exercise the real
# dial guard without a production exception, DNS query or external route.
set -euo pipefail
test "${GITHUB_ACTIONS:-}" = true
fixture="$(mktemp -d)"
trap 'rm -f "$fixture/hosts" "$fixture/fixture.crt" "$fixture/fixture.key"; rmdir "$fixture"' EXIT
printf '%s\n' '127.0.0.1 localhost muse.test' '93.184.216.34 files.test' > "$fixture/hosts"
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=muse.test' \
  -addext 'subjectAltName=DNS:muse.test,DNS:files.test' \
  -keyout "$fixture/fixture.key" -out "$fixture/fixture.crt" 2>/dev/null
sudo -n unshare --net --mount --propagation private bash -eu -c '
  fixture=$1
  uid=$2
  gid=$3
  shift 3
  mount --bind "$fixture/hosts" /etc/hosts
  ip link set lo up
  ip address add 93.184.216.34/32 dev lo
  test -z "$(ip route show default)"
  sysctl -q -w net.ipv4.ip_unprivileged_port_start=443
  exec setpriv --reuid="$uid" --regid="$gid" --clear-groups --no-new-privs \
    env MUSE_TLS_FIXTURE="$fixture" SSL_CERT_FILE="$fixture/fixture.crt" "$@"
' bash "$fixture" "$(id -u)" "$(id -g)" "$@"
