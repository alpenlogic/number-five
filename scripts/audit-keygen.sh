#!/usr/bin/env bash
# Make a private switch administrator's audit recipient key (§9): a 2,048-bit
# RSA private key and a self-signed PEM certificate signed with SHA-256.
#
#   scripts/audit-keygen.sh DIR
#
# DIR (created 0700 when missing) gets key.pem (0600) and cert.pem. Give the
# switch only cert.pem, as audit.recipientCertificate; keep key.pem with the
# administrator, back it up privately, and decrypt with 5xb-audit. The
# certificate is just a container for the public key: the switch checks no
# subject, issuer or validity. Existing key material is never replaced.
set -euo pipefail

usage() { echo "usage: $0 DIR" >&2; exit 2; }
[ $# -eq 1 ] || usage
dir=$1
umask 077

if [ -L "$dir" ]; then
  echo "$dir is a symbolic link; give a real directory" >&2
  exit 1
fi
mkdir -p "$dir"
if [ ! -d "$dir" ] || [ ! -O "$dir" ]; then
  echo "$dir must be a directory owned by you" >&2
  exit 1
fi
case $(uname -s) in
  Darwin | *BSD) mode=$(stat -f %Lp "$dir") ;;
  *) mode=$(stat -c %a "$dir") ;; # GNU coreutils
esac
if [ "$mode" != 700 ]; then
  echo "$dir has mode $mode; it must be 700 (chmod 700 $dir)" >&2
  exit 1
fi
for f in key.pem cert.pem; do
  if [ -e "$dir/$f" ] || [ -L "$dir/$f" ]; then
    echo "$dir/$f already exists; existing key material is never replaced" >&2
    exit 1
  fi
done

work=$(mktemp -d "$dir/.audit-keygen.XXXXXX")
cleanup() { rm -rf "${work:?}"; }
trap cleanup EXIT

openssl req -x509 -newkey rsa:2048 -sha256 -nodes -days 3650 \
  -subj "/CN=5XB audit recipient" \
  -keyout "$work/key.pem" -out "$work/cert.pem" 2>/dev/null
chmod 600 "$work/key.pem"
chmod 644 "$work/cert.pem"

# Hard links never replace an existing file, so a race cannot clobber one.
ln "$work/key.pem" "$dir/key.pem"
if ! ln "$work/cert.pem" "$dir/cert.pem"; then
  rm -f "$dir/key.pem"   # never leave a key without its certificate
  echo "could not install $dir/cert.pem" >&2
  exit 1
fi

echo "Private key: $dir/key.pem (keep it; never give it to the switch)"
echo "Certificate: $dir/cert.pem (set audit.recipientCertificate to this file)"
openssl x509 -in "$dir/cert.pem" -noout -pubkey | openssl pkey -pubin -outform DER 2>/dev/null \
  | openssl dgst -sha256 -r | awk '{print "Recipient fingerprint: sha256:" $1}'
