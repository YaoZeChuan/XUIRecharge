#!/usr/bin/env bash
set -Eeuo pipefail

usage() {
  echo "用法: $0 镜像包.tar.gz 镜像标签"
  echo "镜像包旁必须有对应的 .sha256 文件；请使用版本标签并在原 Compose 项目中运行。"
}

die() {
  echo "错误: $*" >&2
  exit 1
}

if [[ $# -eq 1 && $1 == "--help" ]]; then
  usage
  exit 0
fi
if [[ $# -ne 2 ]]; then
  usage >&2
  exit 1
fi

archive_dir=$(cd -- "$(dirname -- "$1")" && pwd -P) || die "找不到镜像包目录"
archive="$archive_dir/$(basename -- "$1")"
source_image=$2
[[ -f "$archive" ]] || die "找不到镜像包: $archive"
[[ -f "$archive.sha256" ]] || die "找不到校验文件: $archive.sha256"
[[ -n "$source_image" && "$source_image" != -* ]] || die "镜像标签无效"
[[ "$source_image" != "xui-recharge:local" ]] || die "请指定镜像包中的版本标签，不要使用 xui-recharge:local"
command -v docker >/dev/null || die "请先安装 Docker 和 Docker Compose"
command -v sha256sum >/dev/null || die "请先安装 sha256sum"
docker compose version >/dev/null || die "请先安装 Docker Compose 插件"

expected=$(awk 'NR == 1 {print $1}' "$archive.sha256")
[[ "$expected" =~ ^[[:xdigit:]]{64}$ ]] || die "校验文件格式无效"
actual=$(sha256sum -- "$archive")
actual=${actual%% *}
[[ ${expected,,} == ${actual,,} ]] || die "镜像包 SHA256 校验失败"
echo "镜像包 SHA256 校验通过。"

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
cd -- "$script_dir/.."
[[ -f .env ]] || die "原 Compose 目录中缺少 .env"
[[ $(docker compose config --images) == "xui-recharge:local" ]] || die "Compose 镜像不是预期的 xui-recharge:local，请检查配置"
container=$(docker compose ps -q recharge)
[[ -n "$container" ]] || die "原 recharge 容器未运行，请检查 Compose 项目目录"
[[ $(docker inspect --format '{{.State.Running}}' "$container") == true ]] || die "原 recharge 容器未运行"
[[ $(docker inspect --format '{{range .Mounts}}{{if eq .Destination "/app/data"}}yes{{end}}{{end}}' "$container") == yes ]] || die "原容器未挂载 /app/data，无法安全备份"
[[ $(docker inspect --format '{{range .Config.Env}}{{if eq . "DATABASE_PATH=/app/data/recharge.db"}}yes{{end}}{{end}}' "$container") == yes ]] || die "数据库路径不是 /app/data/recharge.db，请手动备份并检查配置"

old_image=$(docker inspect --format '{{.Image}}' "$container")
backup_tag="xui-recharge:before-$(date -u +%Y%m%d%H%M%S)-$$"
docker tag "$old_image" "$backup_tag"
echo "旧镜像已保留为: $backup_tag"

if ! load_output=$(docker load -i "$archive"); then
  docker tag "$old_image" xui-recharge:local || true
  die "镜像导入失败"
fi
# 导入包可能同时带有 local 标签；重建容器前始终保留原镜像。
docker tag "$old_image" xui-recharge:local
printf '%s\n' "$load_output"
printf '%s\n' "$load_output" | grep -Fxq -- "Loaded image: $source_image" || die "镜像包中没有指定的标签: $source_image"
image_platform=$(docker image inspect --format '{{.Os}}/{{.Architecture}}' "$source_image")
server_platform=$(docker version --format '{{.Server.Os}}/{{.Server.Arch}}')
[[ "$image_platform" == "$server_platform" ]] || die "镜像架构 $image_platform 与服务器 $server_platform 不匹配"

umask 077
backup_root=${XUI_BACKUP_DIR:-$HOME/xui-recharge-backups}
mkdir -p -- "$backup_root"
backup_root=$(cd -- "$backup_root" && pwd -P)
backup_dir=$(mktemp -d "$backup_root/recharge-$(date -u +%Y%m%d%H%M%S)-XXXXXXXX")

restart_original=1
resume_original() {
  status=$?
  if (( restart_original )); then
    echo "更新未完成，正在尝试启动原容器。" >&2
    docker compose start recharge >&2 || echo "无法自动启动原容器，请检查 docker compose ps。" >&2
  fi
  exit "$status"
}
trap resume_original EXIT

echo "正在停止服务并备份数据；服务将短暂停止。"
docker compose stop --timeout 30 recharge
docker cp "$container:/app/data/." "$backup_dir/"
[[ -s "$backup_dir/recharge.db" ]] || die "备份中未找到数据库，原容器将重新启动；检查 $backup_dir"
echo "数据备份: $backup_dir"

docker tag "$source_image" xui-recharge:local
restart_original=0
if ! docker compose up -d --no-deps --no-build --pull never --force-recreate recharge; then
  die "新容器启动失败。旧镜像: $backup_tag；数据备份: $backup_dir。请检查日志后手动恢复。"
fi

for ((attempt = 0; attempt < 45; attempt++)); do
  new_container=$(docker compose ps -a -q recharge)
  health=$(docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}no-healthcheck{{end}}' "$new_container" 2>/dev/null || true)
  case "$health" in
    healthy)
      echo "更新完成，健康检查通过。"
      echo "旧镜像: $backup_tag"
      echo "数据备份: $backup_dir"
      exit 0
      ;;
    unhealthy|no-healthcheck)
      break
      ;;
  esac
  sleep 2
done

die "新容器健康检查未通过。旧镜像: $backup_tag；数据备份: $backup_dir。请查看 docker compose logs recharge。"
