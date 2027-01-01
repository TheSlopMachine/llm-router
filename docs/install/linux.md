# Install on Linux

## APT (Debian 12+, Ubuntu 22.04+)

```sh
sudo curl -fsSLo /etc/apt/sources.list.d/theslopmachine.sources https://theslopmachine.github.io/llm-packages/apt/theslopmachine.sources
sudo apt update && sudo apt install llm-router
```

## DNF (Fedora, RHEL)

```sh
sudo curl -fsSLo /etc/yum.repos.d/theslopmachine.repo https://theslopmachine.github.io/llm-packages/rpm/theslopmachine.repo
sudo dnf install llm-router
```

## Zypper (openSUSE)

```sh
sudo zypper addrepo https://theslopmachine.github.io/llm-packages/rpm/theslopmachine.repo
sudo zypper install llm-router
```

## APK (Alpine)

Run as root:

```sh
wget -qO /etc/apk/keys/theslopmachine.rsa.pub https://theslopmachine.github.io/llm-packages/keys/theslopmachine.rsa.pub
echo https://theslopmachine.github.io/llm-packages/apk >> /etc/apk/repositories
apk update && apk add llm-router
```

## Nix

```sh
nix profile install github:TheSlopMachine/llm-packages#llm-router
```

## From source

```sh
make install
```

## Start the service

Packages install a service that does not start on its own:

```sh
sudo llm-router passwd
sudo llm-router daemon enable --now
```

Settings live in `/etc/llm-router/.env`. Back up the configuration directory with your data because keys cannot be decrypted without `credentials.key`.
