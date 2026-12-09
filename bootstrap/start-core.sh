if [ "$(id -u)" -ne 0 ]; then SUDO="sudo -n"; else SUDO=""; fi
DATA_DIR="/var/lib/havnr"
FORCE_RECREATE="${FORCE_RECREATE:-0}"

SOCK="/run/havnr/admin.sock"
HOST_NAME="$(hostname 2>/dev/null || uname -n 2>/dev/null || echo havnr-node)"

SERVICE_EXISTS=0
if $SUDO docker service inspect havnr-core >/dev/null 2>&1; then
  SERVICE_EXISTS=1
fi
CORE_CID="$($SUDO docker ps -q --filter label=com.docker.swarm.service.name=havnr-core | head -n 1)"

if [ "$FORCE_RECREATE" != "1" ] && [ "$SERVICE_EXISTS" = "1" ] && [ -n "$CORE_CID" ] && $SUDO test -S "$SOCK"; then
  echo "==> havnr-core is already running; skipping service recreate"
else
  $SUDO mkdir -p "$DATA_DIR" /run/havnr

  echo "==> Pulling $IMAGE"
  if ! $SUDO docker pull "$IMAGE"; then
    echo "!! Failed to pull $IMAGE"
    exit 1
  fi

  # Bound the --detach=false convergence wait so a crash-looping task cannot hang forever.
  WAIT=""
  if command -v timeout >/dev/null 2>&1; then
    WAIT="timeout 120"
  fi

  if [ "$SERVICE_EXISTS" = "1" ]; then
    echo "==> Updating havnr-core service"
    # shellcheck disable=SC2086
    if ! $SUDO $WAIT docker service update --detach=false --force --args "--data-dir $DATA_DIR" --image "$IMAGE" havnr-core >/dev/null; then
      echo "!! Failed to update havnr-core service"
      $SUDO docker service ps --no-trunc havnr-core 2>&1 || true
      $SUDO docker service logs --tail 30 havnr-core 2>&1 || true
      exit 1
    fi
    UPDATE_STATE="$($SUDO docker service inspect --format '{{if .UpdateStatus}}{{.UpdateStatus.State}}{{end}}' havnr-core 2>/dev/null || true)"
    if [ -n "$UPDATE_STATE" ] && [ "$UPDATE_STATE" != "completed" ]; then
      echo "!! havnr-core service update failed ($UPDATE_STATE)"
      $SUDO docker service ps --no-trunc havnr-core 2>&1 || true
      $SUDO docker service logs --tail 30 havnr-core 2>&1 || true
      exit 1
    fi
  else
    echo "==> Starting havnr-core service"
    # shellcheck disable=SC2086
    if ! $SUDO $WAIT docker service create \
      --detach=false \
      --name havnr-core \
      --replicas 1 \
      --constraint node.role==manager \
      --network havnr \
      --hostname "$HOST_NAME" \
      --label dev.havnr.managed=true \
      --container-label dev.havnr.managed=true \
      --restart-condition any \
      --update-parallelism 1 \
      --update-order stop-first \
      --update-failure-action rollback \
      --health-interval 5s \
      --mount type=bind,src=/var/run/docker.sock,dst=/var/run/docker.sock \
      --mount "type=bind,src=$DATA_DIR,dst=$DATA_DIR" \
      --mount type=bind,src=/run/havnr,dst=/run/havnr \
      --mount type=bind,src=/proc,dst=/host/proc,readonly \
      "$IMAGE" --data-dir "$DATA_DIR" >/dev/null; then
      echo "!! Failed to start havnr-core service"
      $SUDO docker service ps --no-trunc havnr-core 2>&1 || true
      $SUDO docker service logs --tail 30 havnr-core 2>&1 || true
      exit 1
    fi
  fi

  i=0
  while ! $SUDO test -S "$SOCK" && [ $i -lt 100 ]; do sleep 0.2; i=$((i+1)); done
  if ! $SUDO test -S "$SOCK"; then
    echo "!! $SOCK was not created"
    $SUDO docker service logs --tail 30 havnr-core 2>&1 || true
    exit 1
  fi
  echo "==> havnr-core is running"
fi
