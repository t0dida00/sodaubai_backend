# Deploying to one server

The whole site runs on one Ubuntu server with Docker: Caddy (HTTPS), the
Next.js app, the Go API and PostgreSQL. Images are built by GitHub Actions on
every push to `main` and pulled by the server, which is too small to build on.

The Facebook crawler is **not** on the server: it needs Chrome and a person who
can see the login window. It runs on a desktop machine against the server's
database (last section).

## First time

On the server, as the `deploy` user (Docker installed, ports 80 and 443 open):

```bash
mkdir -p ~/sodaubai && cd ~/sodaubai
base=https://raw.githubusercontent.com/t0dida00/sodaubai_backend/main/deploy
curl -fsSLO $base/compose.yml -O $base/Caddyfile -O $base/backup.sh -o .env $base/.env.example
chmod 600 .env && chmod +x backup.sh
nano .env            # DOMAIN, POSTGRES_PASSWORD, INTERNAL_TOKEN (see the comments in it)
docker compose up -d
docker compose ps    # postgres, api, web, caddy "running"; migrate "exited (0)"
```

Create the first editor account (the password is typed, not shown in `ps`):

```bash
docker compose run --rm -it api /app/editor create -email you@example.com -name "Your name"
```

Then open `https://<DOMAIN>/admin/login`.

Nightly database backup at 03:00, kept 7 days in `~/backups`:

```bash
(crontab -l 2>/dev/null; echo "0 3 * * * $HOME/sodaubai/backup.sh") | crontab -
```

## Behind Cloudflare

1. Add the domain's A record pointing at the server with the proxy **off** (grey cloud, "DNS only") and start the stack: Caddy needs to be reached directly once to get its certificate.
2. Once `https://<DOMAIN>` works, turn the proxy on (orange cloud) and set SSL/TLS → **Full (strict)**. "Flexible" makes a redirect loop.
3. Set `CLIENT_IP_HEADER=cf-connecting-ip` in `.env` and run `docker compose up -d`. Without it every visitor looks like Cloudflare, and the rate limits and login throttling hit everyone at once.

## Updating

After a push to `main` and a green "image" workflow in both repositories:

```bash
cd ~/sodaubai && docker compose pull && docker compose up -d && docker image prune -f
```

Migrations run by themselves before the API starts.

## Looking at it

```bash
docker compose logs -f api      # or web, caddy, postgres
docker stats --no-stream        # memory per container
df -h /                         # disk: media copies live in the "media" volume
```

Restore a backup: `gunzip -c ~/backups/<file>.sql.gz | docker compose exec -T postgres psql -U sodaubai sodaubai` (into an empty database).

## The crawler, on a desktop machine

Open a tunnel to the server's database and run the crawler through it:

```bash
ssh -N -L 55433:127.0.0.1:5432 deploy@<server>          # keep it open
export DATABASE_URL='postgres://sodaubai:<POSTGRES_PASSWORD>@localhost:55433/sodaubai?sslmode=disable'
go run ./cmd/crawler login -bot "<bot name>"             # once per account, in the browser window
go run ./cmd/crawler run                                 # keeps crawling due channels
```

The admin's "Crawl now" and "Log in" buttons answer that the crawler is off,
because the API on the server runs without it.
