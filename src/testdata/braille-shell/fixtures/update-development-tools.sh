#!/bin/sh
# Replace Development Tools installed by older unlocks. Their builds contain the
# shell this package now provides; the current build opens this package instead.
# ROOT is only for disposable host tests.
set -eu
PATH=/opt/bin:/opt/sbin:/usr/sbin:/usr/bin:/sbin:/bin
export PATH
root=${1:-}
live=0
[ -n "$root" ] || live=1
target=$root/usr/sbin/development-tools
new=$root/opt/lib/braille-shell/development-tools
marker=$root/etc/ssh-unlock-development-tools
note() { echo "Braille Shell: $*" >&2; }

# Only an unlock-managed regular file is replaced.
[ -f "$marker" ] && [ ! -L "$marker" ] || exit 0
[ ! -L "$root/usr" ] && [ ! -L "$root/usr/sbin" ] && [ ! -L "$target" ] && [ -f "$target" ] || exit 0
[ -f "$new" ] && [ ! -L "$new" ] || { note 'bundled Development Tools is missing'; exit 1; }
current=$(sha256sum "$target") && current=${current%% *}
wanted=$(sha256sum "$new") && wanted=${wanted%% *}
[ "$current" != "$wanted" ] || exit 0
case "$current" in
    # Releases 0.1 and 0.2.
    18dd4dcd541c92674bc400ebcac08802dee8d15600c871efc08d4783bde6d107) ;;
    # Releases 0.3 to 0.3.2.
    ad1b5e2bba102d306969a342f6eb1828e0b497bd3f3072a2414f73d143c02677) ;;
    *) note 'Development Tools is an unrecognized build; left unchanged'; exit 0 ;;
esac
if [ "$live" = 1 ]; then
    # The last entry for / is the mount in effect.
    options=$(awk '$2 == "/" {options = $4} END {print options}' /proc/mounts)
    case ",$options," in *,ro,*) note 'root filesystem is read-only; Development Tools left unchanged'; exit 0 ;; esac
fi
temporary=$target.braille-shell.$$
trap 'rm -f "$temporary"' 0
cp "$new" "$temporary"
chmod 755 "$temporary"
check=$(sha256sum "$temporary") && check=${check%% *}
[ "$check" = "$wanted" ] || { note 'Development Tools copy failed verification'; exit 1; }
# A running Development Tools keeps its old copy until the restart this package
# already requires; Baker loads Braille Shell's activity at that restart too.
mv -f "$temporary" "$target"
sync
echo 'Braille Shell: updated Development Tools; it opens Braille Shell after a restart.'
