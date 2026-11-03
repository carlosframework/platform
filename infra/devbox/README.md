# Devbox mode: one-time install

Devbox mode lets anyone with an account on this machine publish a link such as https://shop.devbox.example.com. The link is open to the tailnet only, and it points at their own dev server or at a folder of static files. Someone with root does the steps below once. After that nobody needs root or sudo, and nothing runs as root.

## Install, once, as root

Create the service user. It is a system account with no login, and nobody else can read its files.

```sh
useradd --system --user-group --no-create-home \
  --home-dir /var/lib/carlos-devbox --shell /usr/sbin/nologin carlos-devbox
```

Install the carlos binary and the unit file. The unit runs as that user and may bind port 443 and nothing else.

```sh
install -m 0755 carlos /usr/local/bin/carlos
install -m 0644 infra/devbox/carlos-devbox.service /etc/systemd/system/carlos-devbox.service
systemctl daemon-reload
```

Write the environment file, readable only by the service user. It holds the devbox's tailnet address and domain, and the AWS key for the certificate challenge record.

```sh
aws iam create-user --user-name carlos-devbox-acme
aws iam create-access-key --user-name carlos-devbox-acme
install -d -m 0750 -o root -g carlos-devbox /etc/carlos-devbox
install -m 0600 -o carlos-devbox -g carlos-devbox /dev/null /etc/carlos-devbox/env
"${EDITOR:-vi}" /etc/carlos-devbox/env
```

```sh
# /etc/carlos-devbox/env
CARLOS_DEVBOX_LISTEN=100.64.0.10:443
CARLOS_DEVBOX_DOMAIN=devbox.example.com
CARLOS_WILDCARD_DOMAINS=devbox.example.com
CARLOS_DATA_DIR=/var/lib/carlos-devbox
CARLOS_DNS_PROVIDER=route53
AWS_ACCESS_KEY_ID=AKIA...
AWS_SECRET_ACCESS_KEY=...
```

Create the IAM policy from route53-acme-policy.json, attach it to the key, and enable the unit.

```sh
ZONE_ID=Z0123456789EXAMPLE
DOMAIN=devbox.example.com
sed -e "s/HOSTED_ZONE_ID/$ZONE_ID/" -e "s/devbox\.example\.com/$DOMAIN/" \
  infra/devbox/route53-acme-policy.json > policy.json
aws iam create-policy --policy-name carlos-devbox-acme --policy-document file://policy.json
aws iam attach-user-policy --user-name carlos-devbox-acme \
  --policy-arn arn:aws:iam::123456789012:policy/carlos-devbox-acme
systemctl enable --now carlos-devbox
journalctl -u carlos-devbox -f
```

## Install on macOS, once, as root

On a Mac, launchd binds port 443 on the tailnet address as root and hands the open socket to the service. The service runs as its own user, so no carlos process runs as root. Follow these steps instead of the Linux ones above.

Create the service user and its group, both called _carlos-devbox. It is a hidden account with no login and no home folder.

Give both the same ID, a number below 500 that no user or group has yet. The commands below use 451.

```sh
dscl . -list /Users UniqueID | sort -n -k2
dscl . -list /Groups PrimaryGroupID | sort -n -k2

dscl . -create /Groups/_carlos-devbox
dscl . -create /Groups/_carlos-devbox PrimaryGroupID 451
dscl . -create /Groups/_carlos-devbox RealName "carlos devbox"
dscl . -create /Users/_carlos-devbox
dscl . -create /Users/_carlos-devbox UniqueID 451
dscl . -create /Users/_carlos-devbox PrimaryGroupID 451
dscl . -create /Users/_carlos-devbox RealName "carlos devbox"
dscl . -create /Users/_carlos-devbox UserShell /usr/bin/false
dscl . -create /Users/_carlos-devbox NFSHomeDirectory /var/empty
dscl . -create /Users/_carlos-devbox Password '*'
dscl . -create /Users/_carlos-devbox IsHidden 1
```

Create the service's folders: one for its data, private to the service user, and one for the registrar socket, which every account can reach. Create the log file as well, owned by the service user.

```sh
install -d -m 0700 -o _carlos-devbox -g _carlos-devbox /usr/local/var/carlos-devbox
install -d -m 0755 -o _carlos-devbox -g _carlos-devbox /usr/local/var/run/carlos-devbox
install -d -m 0755 /usr/local/var/log
touch /usr/local/var/log/carlos-devbox.log
chown _carlos-devbox:_carlos-devbox /usr/local/var/log/carlos-devbox.log
chmod 0640 /usr/local/var/log/carlos-devbox.log
```

Write the environment file, private to the service user. It holds this Mac's tailnet address, the devbox domain, the data folder and the AWS key for the certificate challenge record. The service reads this file itself, because every account can read a plist.

```sh
install -d -m 0750 -o root -g _carlos-devbox /usr/local/etc/carlos-devbox
touch /usr/local/etc/carlos-devbox/env
chown _carlos-devbox:_carlos-devbox /usr/local/etc/carlos-devbox/env
chmod 0600 /usr/local/etc/carlos-devbox/env
"${EDITOR:-vi}" /usr/local/etc/carlos-devbox/env
```

```sh
# /usr/local/etc/carlos-devbox/env
CARLOS_DEVBOX_LISTEN=100.64.0.10:443
CARLOS_DEVBOX_DOMAIN=devbox.example.com
CARLOS_WILDCARD_DOMAINS=devbox.example.com
CARLOS_DATA_DIR=/usr/local/var/carlos-devbox
CARLOS_DNS_PROVIDER=route53
AWS_ACCESS_KEY_ID=AKIA...
AWS_SECRET_ACCESS_KEY=...
```

Install the carlos binary and the plist. In the plist, replace 100.64.0.10 with this Mac's tailnet address, the same one as in CARLOS_DEVBOX_LISTEN. The service refuses to start if launchd hands it a socket on any other address.

```sh
install -d -m 0755 /usr/local/bin
install -m 0755 carlos /usr/local/bin/carlos
install -m 0644 -o root -g wheel infra/devbox/com.carlosframework.devbox.plist \
  /Library/LaunchDaemons/com.carlosframework.devbox.plist
TAILNET_IP=100.64.0.10
sed -i '' "s/100\.64\.0\.10/$TAILNET_IP/" /Library/LaunchDaemons/com.carlosframework.devbox.plist
```

Create the IAM user, key and policy as in the Linux steps above, then load the service.

```sh
launchctl bootstrap system /Library/LaunchDaemons/com.carlosframework.devbox.plist
tail -f /usr/local/var/log/carlos-devbox.log
```

If the tailnet is not up when launchd loads the service, launchd cannot bind the address. Once the tailnet is up, start the service again.

```sh
launchctl kickstart -k system/com.carlosframework.devbox
```

Then add the DNS record and run the checks below. On a Mac, use lsof instead of ss to see what is listening, and read the log file instead of journalctl.

```sh
ls /usr/local/var/carlos-devbox/certs
grep -i acme /usr/local/var/log/carlos-devbox.log
lsof -nP -iTCP -sTCP:LISTEN | grep carlos
```

## DNS

Add one A record, by hand, once: *.devbox.example.com pointing at this machine's tailnet IPv4 address.

```
*.devbox.example.com.  300  IN  A  100.64.0.10
```

## Visitor identity and private links

The service tells each link's upstream who is visiting, in the Carlos-Visitor-Login, Carlos-Visitor-Name and Carlos-Visitor-Node headers. It removes any a visitor sends, so a tool behind a link can trust them.

Tailscale names a device's owner, not the person using it. So a visit from this machine, or from any node listed in CARLOS_DEVBOX_SHARED_NODES, carries no identity, and a link shared with --allow refuses it.

Add every other shared machine, such as another devbox, to CARLOS_DEVBOX_SHARED_NODES in the environment file, as machine names separated by commas.

```sh
CARLOS_DEVBOX_SHARED_NODES=devbox-2
```

The service user asks tailscaled who each visitor is. If it cannot, every visitor is anonymous, and links shared with --allow refuse everyone.

The service creates /run/carlos-devbox/sockets when it starts. Any account can create a socket there, but nobody can list the folder, and only a socket's owner can remove it.

## Check that it works

- [ ] As an ordinary user, then again as an agent account, run a dev server on 127.0.0.1, publish it, open the link from another device on the tailnet, and see an edit appear through live reload.

  ```sh
  npx vite --host 127.0.0.1 --port 5173
  carlos devbox share --port 5173 shop
  ```

- [ ] Publish a folder and see it with its _headers file applied.

  ```sh
  carlos devbox share --dir ./dist docs
  curl -sI https://docs.devbox.example.com/
  ```

- [ ] Try to repoint or remove the other account's link. Both must be refused, and carlos devbox list must show both links with their owners.

  ```sh
  carlos devbox share --port 5174 shop
  carlos devbox unshare shop
  carlos devbox list
  ```

- [ ] Check that no certificate order was placed for any name the wildcard does not cover, and that nothing listens on any address except the tailnet one.

  ```sh
  ls /var/lib/carlos-devbox/certs
  journalctl -u carlos-devbox | grep -i acme
  ss -ltnp | grep carlos
  ```

- [ ] Share a socket link and open it from another device. Check that another account on this machine cannot connect to the socket.

  ```sh
  carlos devbox share --socket /run/carlos-devbox/sockets/shop.sock shop
  curl --unix-socket /run/carlos-devbox/sockets/shop.sock http://localhost/
  ```

- [ ] Share a link with --allow and your own login. Check that it opens from your own device and shows the private page from a browser on this machine.

  ```sh
  carlos devbox share --socket /run/carlos-devbox/sockets/shop.sock --allow alice@github shop
  carlos devbox list --allowed
  ```

A dev server that checks the Host header needs the devbox domain added once per project. In Vite that is server.allowedHosts, and in Rails it is config.hosts.

```js
// vite.config.js
server: { allowedHosts: ['.devbox.example.com'] }
```

```ruby
# config/environments/development.rb
config.hosts << '.devbox.example.com'
```

Live reload must connect on port 443. In Vite, set hmr.clientPort to 443.

```js
// vite.config.js
server: { hmr: { clientPort: 443 } }
```

Loopback ports are shared by every account on this machine. The owner of a link controls where its name points, but not who is listening on that port.

If you work through an AI agent, run both the dev server and carlos devbox share outside the agent's sandbox. A dev server started inside the sandbox listens where the devbox cannot reach it, and the sandbox also stops the command from reaching the devbox service.
