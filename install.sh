#!/usr/bin/env sh
set -eu

repo=${LARK_REPO:-richardsondx/IronLark}
version=${LARK_VERSION:-latest}
dest=${LARK_INSTALL_DIR:-"$HOME/.local/bin"}
os=$(uname -s | tr '[:upper:]' '[:lower:]')
arch=$(uname -m)
case "$arch" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) echo "Unsupported processor: $arch" >&2; exit 1 ;;
esac
case "$os" in
  linux|darwin) ;;
  *) echo "Unsupported OS: $os" >&2; exit 1 ;;
esac
asset="lark_${os}_${arch}.tar.gz"
base="https://github.com/$repo/releases"
if [ "$version" = latest ]; then
  base="$base/latest/download"
else
  base="$base/download/$version"
fi
for tool in curl tar awk install; do
  command -v "$tool" >/dev/null || { echo "Missing $tool" >&2; exit 1; }
done
if [ -e "$dest/lk" ] || [ -L "$dest/lk" ]; then
  case "$(readlink "$dest/lk" || true)" in
    lark|"$dest/lark") ;;
    *) echo "Existing $dest/lk is not an IronLark link. Choose LARK_INSTALL_DIR." >&2; exit 1 ;;
  esac
fi
if [ -L "$dest/lark" ] || [ -d "$dest/lark" ]; then
  echo "Refusing to replace a symlink or directory at $dest/lark" >&2
  exit 1
fi
mkdir -p "$dest"
tmp=$(mktemp -d "$dest/.ironlark.XXXXXXXX")
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' INT TERM HUP
echo "Fetching $asset from $repo ($version)"
curl -fsSL --retry 2 "$base/$asset" -o "$tmp/$asset"
curl -fsSL --retry 2 "$base/checksums.txt" -o "$tmp/checksums.txt"
expected=$(awk -v asset="$asset" '$2 == asset {print $1}' "$tmp/checksums.txt")
if command -v sha256sum >/dev/null; then
  digest=$(sha256sum "$tmp/$asset")
elif command -v shasum >/dev/null; then
  digest=$(shasum -a 256 "$tmp/$asset")
else
  echo "Install sha256sum or shasum to verify the release" >&2
  exit 1
fi
if [ -z "$expected" ] || [ "$expected" != "${digest%% *}" ]; then
  echo "SHA-256 verification failed for $asset" >&2
  exit 1
fi
tar -xOzf "$tmp/$asset" lark > "$tmp/lark"
test -s "$tmp/lark"
install -m 755 "$tmp/lark" "$tmp/verified"
mv -f "$tmp/verified" "$dest/lark"
ln -sf lark "$dest/lk"
echo "SHA-256 verified. Installed $dest/lark and $dest/lk"
case ":$PATH:" in
  *":$dest:"*) ;;
  *) printf 'Add %s to PATH for this shell or use the absolute path below.\n' "$dest" ;;
esac
printf 'Check the build with "%s/lk" version --verbose\n' "$dest"
printf 'For first-time OpenAI setup run "%s/lk" init in your own terminal.\n' "$dest"
