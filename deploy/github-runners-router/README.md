# Legacy Pikachu runner pool (host maintenance only)

Repository CI jobs now use ephemeral `router-arc` Actions Runner Controller
pods on DigitalOcean Kubernetes. See [the current CI runbook](../../docs/ci-arc-runners.md).
This legacy Compose runbook is retained only for host maintenance, including
`runner-cache-trim.yml`; do not route ordinary CI back here or copy privileged
host-container settings into ARC pods.

Compose project on this host: `~/github-runners-router-compose`  
GitHub labels: `self-hosted`, `Linux`, `X64`, `router`  
Repo: https://github.com/metrum-ai/router

## Quick commands

```bash
cd ~/github-runners-router-compose

./manage.sh status      # compose ps + GitHub runner list
./manage.sh start       # up -d
./manage.sh stop        # down
./manage.sh restart     # force-recreate from current images
./manage.sh logs        # follow all container logs
./manage.sh logs runner-1
./manage.sh rebuild     # new registration token + image build + recreate
./manage.sh register-token
```

Equivalent raw compose (if you prefer):

```bash
cd ~/github-runners-router-compose
sudo docker-compose ps
sudo docker-compose up -d
sudo docker-compose down
sudo docker-compose up -d --force-recreate
sudo docker-compose logs -f --tail=100
sudo docker-compose build && sudo docker-compose up -d --force-recreate
```

## First-time / token

1. Ensure `.env` exists (`cp .env.example .env && chmod 600 .env`).
2. Set `RUNNER_TOKEN` (preferred) or `ACCESS_TOKEN`:

```bash
gh api -X POST repos/metrum-ai/router/actions/runners/registration-token --jq .token
# paste into .env as RUNNER_TOKEN=...
./manage.sh start
```

Tokens expire in about an hour. If containers loop on registration errors, run `./manage.sh rebuild`.

## Design notes

- The image installs its tools as root, then runs the base entrypoint and jobs as
  the `runner` user with `RUN_AS_ROOT=false`. Validate runner registration,
  work-volume ownership, and bubblewrap support in the target environment before
  rollout; these require a container runtime and cannot be proven by manifest scans.
- The image builds OpenSSH 10.6p2 from the pinned upstream source into `/usr/local`
  and removes Ubuntu's 9.6 client. `scripts/pqc_ssh.py` needs 9.9 or later. Ubuntu
  security updates no longer cover SSH here: to upgrade, verify the new tarball's
  signature, then change `OPENSSH_VERSION` and `OPENSSH_SHA256` together and rebuild.
  Client configuration is in `/usr/local/etc/ssh`, not `/etc/ssh`.
- **3 replicas** (`gha-router-1..3`) so concurrent CI jobs do not share one host `dpkg` lock.
- **Privileged** containers so nested `bubblewrap` user namespaces work for LRP.
- **AppArmor is not required**; LRP CI uses bubblewrap namespaces only.
- **Ephemeral runners**: one job per registration life; compose `restart: unless-stopped` brings a fresh listener back.
- **No Docker-in-Docker / host socket**: do not mount `/var/run/docker.sock`. Release CI publishes binary packages only (`make package`).

## Do not

- Do not start the old bare-metal `~/github-runners-router` listener again with the same labels (jobs will split / fight).
- Do not remount the host Docker socket into these runners.
- Leave `~/github-runners-bench-cli` and `~/github-runners-all-smi` alone; they are separate pools.
