#!/bin/sh
# Install agent-fleet (fleet-hub + fleet-daemon) from GitHub Releases.
#
#   curl -fsSL https://raw.githubusercontent.com/hwhkit/hwh-agent-fleet/main/deploy/install.sh | sh
#
# Environment:
#   VERSION=v0.6.0      a specific release (default: the latest final release)
#   PREFIX=/usr/local   install into $PREFIX/bin (default: /usr/local if
#                       writable, else ~/.local)
#   REPO=owner/name     another fork
# The archive is verified against the release's SHA256SUMS before anything
# is installed. Nothing runs as root unless you run the script as root.
set -eu

REPO=${REPO:-hwhkit/hwh-agent-fleet}
VERSION=${VERSION:-}

say() { printf '%s\n' "$*" >&2; }
die() { say "error: $*"; exit 1; }
need() { command -v "$1" >/dev/null 2>&1 || die "需要 $1"; }

need curl
need tar
case "$(uname -s)" in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	*) die "不支持的系统 $(uname -s)；Windows 请用 deploy/install.ps1" ;;
esac
case "$(uname -m)" in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*) die "不支持的 CPU 架构 $(uname -m)" ;;
esac

if [ -z "$VERSION" ]; then
	VERSION=$(curl -fsSL "https://api.github.com/repos/$REPO/releases/latest" |
		sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n1)
	[ -n "$VERSION" ] || die "查不到最新版本（可用 VERSION=vX.Y.Z 指定）"
fi
name="agent-fleet_${VERSION}_${os}_${arch}"
base="https://github.com/$REPO/releases/download/$VERSION"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM
say "下载 $name.tar.gz ($VERSION)"
curl -fsSL -o "$tmp/$name.tar.gz" "$base/$name.tar.gz" || die "下载失败：$base/$name.tar.gz"
curl -fsSL -o "$tmp/SHA256SUMS" "$base/SHA256SUMS" || die "下载 SHA256SUMS 失败"

want=$(grep -E "[ *]$name\.tar\.gz\$" "$tmp/SHA256SUMS" | cut -d' ' -f1)
[ -n "$want" ] || die "SHA256SUMS 里没有 $name.tar.gz"
if command -v sha256sum >/dev/null 2>&1; then
	got=$(sha256sum "$tmp/$name.tar.gz" | cut -d' ' -f1)
else
	got=$(shasum -a 256 "$tmp/$name.tar.gz" | cut -d' ' -f1)
fi
[ "$want" = "$got" ] || die "校验失败：期望 $want，实际 $got"

tar -C "$tmp" -xzf "$tmp/$name.tar.gz"
if [ -z "${PREFIX:-}" ]; then
	if [ -w /usr/local/bin ]; then PREFIX=/usr/local; else PREFIX=$HOME/.local; fi
fi
mkdir -p "$PREFIX/bin"
for b in fleet-hub fleet-daemon; do
	install -m 0755 "$tmp/$name/$b" "$PREFIX/bin/$b"
done
share="$PREFIX/share/agent-fleet"
mkdir -p "$share"
cp -R "$tmp/$name/deploy" "$tmp/$name/README.md" "$share/"

say "已安装 $VERSION 到 $PREFIX/bin（部署文件在 $share/deploy）"
case ":$PATH:" in *":$PREFIX/bin:"*) ;; *) say "注意：$PREFIX/bin 不在 PATH 中" ;; esac
say ""
say "控制端（被管理的机器）："
say "  fleet-daemon enroll --hub https://<hub 地址> --token <控制台生成的一次性令牌>"
say "  fleet-daemon install --observe"
say "服务端：见 $share/deploy/README.md"
