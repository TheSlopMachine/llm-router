# Install on FreeBSD

## pkg (FreeBSD 14, 15)

Run as root:

```sh
mkdir -p /usr/local/etc/pkg/repos && cd /usr/local/etc/pkg/repos
fetch https://theslopmachine.github.io/llm-packages/freebsd/theslopmachine.conf https://theslopmachine.github.io/llm-packages/keys/theslopmachine.rsa.pub
pkg update && pkg install llm-router
```

## Start the service

```sh
sudo llm-router passwd
sudo llm-router daemon enable --now
```

Settings live in `/usr/local/etc/llm-router/.env`. Back up the configuration directory with your data because keys cannot be decrypted without `credentials.key`.
