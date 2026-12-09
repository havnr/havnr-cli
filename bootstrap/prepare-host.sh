export PATH="$PATH:/usr/sbin:/sbin"
if [ "$(id -u)" -ne 0 ]; then SUDO="sudo -n"; else SUDO=""; fi
if [ -n "$SUDO" ] && ! $SUDO true 2>/dev/null; then
  echo "!! Root or passwordless sudo is required on this server (connect as root@<host> or configure NOPASSWD sudo)." >&2
  exit 1
fi
DATA_DIR="/var/lib/havnr"

if ! command -v docker >/dev/null 2>&1; then
  echo "==> Docker not found; installing Docker Engine..."
  # shellcheck disable=SC1091
  if command -v apk >/dev/null 2>&1; then
    $SUDO apk add --no-cache docker docker-cli-buildx
  elif [ -r /etc/os-release ] && (. /etc/os-release; [ "${ID:-}" = "amzn" ]); then
    $SUDO dnf install -y docker
  elif command -v curl >/dev/null 2>&1; then
    curl -fsSL https://get.docker.com | $SUDO sh
  elif command -v wget >/dev/null 2>&1; then
    wget -qO- https://get.docker.com | $SUDO sh
  elif command -v apt-get >/dev/null 2>&1; then
    $SUDO apt-get update -y && $SUDO apt-get install -y ca-certificates curl && curl -fsSL https://get.docker.com | $SUDO sh
  elif command -v dnf >/dev/null 2>&1; then
    $SUDO dnf install -y ca-certificates curl && curl -fsSL https://get.docker.com | $SUDO sh
  else
    echo "!! Cannot auto-install Docker: neither curl, wget, apt-get, dnf, nor apk is available"
    exit 1
  fi
fi

if ! $SUDO docker info >/dev/null 2>&1; then
  echo "==> Starting Docker daemon..."
  if command -v systemctl >/dev/null 2>&1; then
    $SUDO systemctl enable --now docker || true
  elif command -v rc-service >/dev/null 2>&1; then
    $SUDO rc-update add docker default >/dev/null 2>&1 || true
    $SUDO rc-service docker start || true
  elif command -v service >/dev/null 2>&1; then
    $SUDO service docker start || true
  fi
  d_wait=0
  while ! $SUDO docker info >/dev/null 2>&1 && [ $d_wait -lt 30 ]; do
    sleep 0.5
    d_wait=$((d_wait+1))
  done
  if ! $SUDO docker info >/dev/null 2>&1; then
    echo "!! Docker daemon failed to start"
    exit 1
  fi
fi

if ! getent group havnr >/dev/null 2>&1; then
  if command -v groupadd >/dev/null 2>&1; then
    $SUDO groupadd --system havnr
  elif command -v addgroup >/dev/null 2>&1; then
    $SUDO addgroup -S havnr
  else
    echo "!! Cannot create havnr group: neither groupadd nor addgroup is available" >&2
    exit 1
  fi
fi
if [ "$(id -u)" -ne 0 ]; then
  if command -v usermod >/dev/null 2>&1; then
    $SUDO usermod -aG havnr "$(id -un)"
  elif command -v addgroup >/dev/null 2>&1; then
    $SUDO addgroup "$(id -un)" havnr
  else
    echo "!! Cannot add user to havnr group: neither usermod nor addgroup is available" >&2
    exit 1
  fi
fi

$SUDO mkdir -p "$DATA_DIR" /run/havnr
$SUDO chown root:havnr "$DATA_DIR" /run/havnr
$SUDO chmod 0700 "$DATA_DIR"
$SUDO chmod 0750 /run/havnr

SWARM_STATE="$($SUDO docker info --format '{{.Swarm.LocalNodeState}}' 2>/dev/null || true)"
if [ "$SWARM_STATE" != "active" ]; then
  echo "==> Initializing Docker Swarm"
  if ! $SUDO docker swarm init >/dev/null 2>&1; then
    echo "!! Docker Swarm initialization failed (multiple network interfaces detected)." >&2
    echo "!! Run 'sudo docker swarm init --advertise-addr <HOST_IP>' on this server and retry." >&2
    exit 1
  fi
fi
if ! $SUDO docker network inspect havnr >/dev/null 2>&1; then
  echo "==> Creating overlay network: havnr"
  $SUDO docker network create --driver overlay --attachable --label dev.havnr.managed=true havnr >/dev/null
fi
