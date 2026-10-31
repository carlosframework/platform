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

## DNS

Add one A record, by hand, once: *.devbox.example.com pointing at this machine's tailnet IPv4 address.

```
*.devbox.example.com.  300  IN  A  100.64.0.10
```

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
