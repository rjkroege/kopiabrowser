#!/bin/bash
# rmrepo.sh — remove the KopiaBrowser test repository created by mkrepo.sh.
# Everything (repo, config, cache, logs, fixture source, built kopia binary)
# lives under /tmp/kopiabrowser-testrepo, so this is a plain delete; no global
# state is touched.

set -euo pipefail

rm -rf /tmp/kopiabrowser-testrepo
echo "rmrepo: /tmp/kopiabrowser-testrepo removed"
