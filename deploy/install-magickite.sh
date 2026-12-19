#!/bin/bash
# Publish the kite agent as https://kite.magickite. Run as the owner: sudo ~/work/tools/kite/deploy/install-magickite.sh
# 1) reissue the nginx server cert (same key, same expiry 2027-12-05) with SAN kite.magickite
# 2) append the nginx vhost, test, reload   3) landing-page card   4) kite.apk + kite.exe downloads on https://magickite/
set -euo pipefail
[ "$(id -u)" = 0 ] || { echo "run with sudo"; exit 1; }
HERE=$(cd "$(dirname "$0")" && pwd); CA=/home/magickite/work/magickite-ca; ts=$(date +%Y%m%d-%H%M)
CONF=/etc/nginx/sites-available/magickite.conf; LANDING=/var/www/magickite/index.html; WWW=/var/www/magickite

cp -p $CA/server.cnf $CA/server.cnf.bak-$ts; cp -p $CA/server.crt $CA/server.crt.bak-$ts
cp -p /etc/nginx/tls/magickite.crt /etc/nginx/tls/magickite.crt.bak-$ts; cp -p $CONF /root/magickite.conf.bak-$ts; cp -p $LANDING /root/index.html.bak-$ts
grep -q 'DNS:kite.magickite' $CA/server.cnf || sed -i 's/DNS:kafka.magickite,/DNS:kafka.magickite,DNS:kite.magickite,/' $CA/server.cnf
grep -q 'DNS:kite.magickite' $CA/server.cnf || { echo "could not add SAN to $CA/server.cnf"; exit 1; }
openssl req -new -key $CA/server.key -config $CA/server.cnf -out $CA/server.csr
openssl x509 -req -in $CA/server.csr -CA $CA/ca.crt -CAkey $CA/ca.key -CAserial $CA/ca.srl \
  -extfile $CA/server.cnf -extensions v3 -not_after 20271205064123Z -sha256 -out $CA/server.crt.new
openssl verify -CAfile $CA/ca.crt $CA/server.crt.new
mv $CA/server.crt.new $CA/server.crt; install -m 644 $CA/server.crt /etc/nginx/tls/magickite.crt

grep -q 'server_name kite.magickite' $CONF || cat "$HERE/nginx-kite.magickite.conf" >> $CONF
nginx -t && systemctl reload nginx

grep -q 'kite.magickite' $LANDING || sed -i '\#href="https://netdata.magickite/"#a <a class="card" href="https://kite.magickite/"><b>kite</b><span>Server + PC monitor and control (phone app: <u>/kite.apk</u>, Windows: <u>/kite.exe</u>)</span></a>' $LANDING
install -o root -g root -m 644 "$HERE/../android/dist/kite.apk" $WWW/kite.apk
install -o root -g root -m 644 "$HERE/../bin/kite.exe" $WWW/kite.exe

echo "done (backups: *.bak-$ts). Open https://kite.magickite/  · downloads: https://magickite/kite.apk, https://magickite/kite.exe"
