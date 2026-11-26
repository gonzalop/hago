#!/bin/bash
# Installs a hago release (container image + Podman Quadlets) for the current
# rootless user, or shows what installing would change.
# Run it from the extracted release tarball as the user that runs hago (not root).
#
#   ./install.sh --diff [--with LIST]                     show what would change; changes nothing
#   ./install.sh [--with LIST] [--force]                  load image and install Quadlets
#   ./install.sh --image-only                             load image only (leave Quadlets alone)
#   ./install.sh --quadlets-only [--with LIST] [--force]  install Quadlets only (skip image load)
#
# By default, manages core + Z-Wave Quadlets (hago, zwave-js-ui, zwave-bridge).
# Existing Quadlets are kept unless --force is passed (which saves a .bak
# backup before replacing).
#
# --with LIST adds optional companion Quadlets (comma-separated, repeatable):
#   mariadb, mosquitto, sidecar, all
#
# It never starts or restarts containers; it prints those commands.
# ROOT=/some/dir installs under that directory instead of $HOME (for testing);
# podman and systemctl commands are then only printed.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
ROOT=${ROOT:-}
if [ -n "$ROOT" ]; then
	quadletdir=$ROOT/.config/containers/systemd
else
	quadletdir=${XDG_CONFIG_HOME:-$HOME/.config}/containers/systemd
fi
image_ref="localhost/hago:latest"

usage() { sed -n '2,20s/^# \{0,1\}//p' "$0"; }

mode="install"
force=0
do_image=1
do_quadlets=1
with_list=()

while [ $# -gt 0 ]; do
	case $1 in
	--diff) mode="diff" ;;
	--force) force=1 ;;
	--image-only) do_quadlets=0 ;;
	--quadlets-only) do_image=0 ;;
	--with)
		val=${2:?--with needs a value (mariadb,mosquitto,sidecar,all)}
		IFS=, read -r -a parts <<< "$val"
		with_list+=("${parts[@]}")
		shift
		;;
	--with=*)
		val=${1#--with=}
		if [ -z "$val" ]; then
			echo "install.sh: --with needs a value" >&2
			exit 2
		fi
		IFS=, read -r -a parts <<< "$val"
		with_list+=("${parts[@]}")
		;;
	-h | --help)
		usage
		exit 0
		;;
	*)
		echo "install.sh: unknown argument $1" >&2
		usage >&2
		exit 2
		;;
	esac
	shift
done

if [ "$do_image" = 0 ] && [ "$do_quadlets" = 0 ]; then
	echo "install.sh: --image-only and --quadlets-only cannot be combined" >&2
	exit 2
fi

# Build the list of Quadlet files to manage.
quadlets=(
	hago.container
	zwave-js-ui.container
	zwave-bridge.container
)
add_unique() {
	local item existing
	for item in "$@"; do
		for existing in "${quadlets[@]}"; do
			if [ "$existing" = "$item" ]; then
				continue 2
			fi
		done
		quadlets+=("$item")
	done
}
for opt in "${with_list[@]}"; do
	case $opt in
	mariadb)
		add_unique mariadb.container mariadb-backup.service mariadb-backup.timer
		;;
	mosquitto)
		add_unique mosquitto.container
		;;
	sidecar | ha-sidecar)
		add_unique ha-sidecar.container
		;;
	all)
		add_unique mariadb.container mariadb-backup.service mariadb-backup.timer \
			mosquitto.container ha-sidecar.container
		;;
	*)
		echo "install.sh: unknown --with component: $opt (expected: mariadb, mosquitto, sidecar, all)" >&2
		exit 2
		;;
	esac
done

version="unknown"
if [ -f "$here/VERSION" ]; then
	version=$(head -n 1 "$here/VERSION")
fi
new_id=""
if [ -f "$here/IMAGE_ID" ]; then
	new_id=$(head -n 1 "$here/IMAGE_ID" | sed 's/^sha256://')
fi

# --diff: report every difference; exit 1 when something would change.
if [ "$mode" = diff ]; then
	changes=0
	if [ "$do_image" = 1 ]; then
		if [ -n "$ROOT" ] || ! command -v podman >/dev/null 2>&1; then
			echo "new:     image $image_ref ($version)"
			changes=1
		else
			cur_id=$(podman image inspect --format '{{.Id}}' "$image_ref" 2>/dev/null | sed 's/^sha256://' || true)
			if [ -z "$cur_id" ]; then
				echo "new:     image $image_ref ($version)"
				changes=1
			elif [ -n "$new_id" ] && [ "$cur_id" = "$new_id" ]; then
				echo "same:    image $image_ref ($version, ${cur_id:0:12})"
			else
				echo "differs: image $image_ref (${cur_id:0:12} -> ${new_id:0:12}, $version)"
				changes=1
			fi
		fi
	fi

	if [ "$do_quadlets" = 1 ]; then
		for f in "${quadlets[@]}"; do
			src=$here/quadlet/$f
			dst=$quadletdir/$f
			if [ ! -f "$src" ]; then
				echo "missing: $src" >&2
				exit 1
			fi
			if [ ! -e "$dst" ]; then
				echo "new:     $dst"
				changes=1
			elif diff -u "$dst" "$src"; then
				echo "same:    $dst"
			else
				if [ "$force" = 0 ]; then
					echo "note:    $dst differs (will be kept unless --force is passed)"
				fi
				changes=1
			fi
		done
	fi
	exit "$changes"
fi

if [ -z "$ROOT" ] && [ "$(id -u)" = 0 ]; then
	echo "install.sh: run as the rootless hago user, not root (or use --diff)" >&2
	exit 1
fi

run_podman() {
	if [ -n "$ROOT" ]; then
		echo "(ROOT set, not running) podman $*"
	else
		command podman "$@"
	fi
}

run_systemctl() {
	if [ -n "$ROOT" ]; then
		echo "(ROOT set, not running) systemctl --user $*"
	else
		command systemctl --user "$@"
	fi
}

if [ "$do_image" = 1 ]; then
	if [ ! -f "$here/hago-image.tar" ]; then
		echo "install.sh: missing $here/hago-image.tar" >&2
		exit 1
	fi
	echo "Loading image $image_ref ($version)..."
	run_podman load -i "$here/hago-image.tar"
fi

quadlets_changed=0
if [ "$do_quadlets" = 1 ]; then
	mkdir -p "$quadletdir"
	for f in "${quadlets[@]}"; do
		src=$here/quadlet/$f
		dst=$quadletdir/$f
		if [ ! -f "$src" ]; then
			echo "install.sh: missing $src" >&2
			exit 1
		fi
		if [ ! -e "$dst" ]; then
			install -m 0644 "$src" "$dst"
			echo "installed: $dst"
			quadlets_changed=1
		elif cmp -s "$src" "$dst"; then
			echo "same:      $dst"
		elif [ "$force" = 1 ]; then
			cp -p "$dst" "$dst.bak"
			echo "backup:    $dst.bak"
			install -m 0644 "$src" "$dst"
			echo "installed: $dst"
			quadlets_changed=1
		else
			echo "kept:      $dst (differs; run --diff to review, --force to overwrite)"
		fi
	done
	if [ "$quadlets_changed" = 1 ]; then
		run_systemctl daemon-reload
	fi
fi

if [ -z "$ROOT" ] && [ -f "$quadletdir/zwave-js-ui.container" ] && command -v podman >/dev/null 2>&1; then
	data_dir=${XDG_DATA_HOME:-$HOME/.local/share}/hago
	if [ -f "$data_dir/config/.storage/core.config_entries" ] && [ ! -e "$data_dir/zwave-js-ui/settings.json" ] && podman image exists "$image_ref"; then
		mkdir -p "$data_dir/zwave-js-ui"
		run_podman run --rm -v "$data_dir/config:/config:ro" -v "$data_dir/zwave-js-ui:/store" "$image_ref" zwave-seed /config /store
	fi
fi

echo
echo "Installed hago ($version). Nothing was started or restarted."
if [ -f "$quadletdir/zwave-js-ui.container" ] && grep -q 'REPLACE-WITH-YOUR-ZWAVE-STICK' "$quadletdir/zwave-js-ui.container"; then
	echo "Note: edit $quadletdir/zwave-js-ui.container to set your Z-Wave stick's /dev/serial/by-id/... path."
fi
if [ -z "$ROOT" ] && command -v podman >/dev/null 2>&1; then
	oci_runtime=$(podman info --format '{{.Host.OCIRuntime.Name}}' 2>/dev/null || true)
	if [ -n "$oci_runtime" ] && [ "$oci_runtime" != "crun" ]; then
		echo "Warning: podman is using '$oci_runtime' instead of 'crun'; zwave-js-ui's GroupAdd=keep-groups requires crun (install crun so /dev/zwave is readable)." >&2
	fi
fi
echo
echo "Next steps:"
if [ "$do_quadlets" = 1 ] && [ "$quadlets_changed" = 0 ]; then
	echo "  systemctl --user restart hago.service"
	echo "  systemctl --user restart zwave-bridge.service  # if hago image updated"
else
	echo "  systemctl --user restart hago.service"
	echo "  systemctl --user restart zwave-js-ui.service zwave-bridge.service"
fi
echo "  systemctl --user status hago.service zwave-js-ui.service zwave-bridge.service"
