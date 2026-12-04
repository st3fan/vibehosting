# Vibehosting

Create little mobile web apps through an MCP client, preview changes on your phone, and publish a stable version. One Go service serves static HTML/CSS/JS, provides a PWA manifest and icons, and reloads development pages over Server-Sent Events (SSE). No database, build pipeline, or offline service worker.

## Run locally

```sh
cp .env.example .env
# Generate a token, then set VIBE_MCP_TOKEN in .env.
openssl rand -hex 32
docker compose up --build
```

Use `http://mcp.localhost:8080/mcp` with a Streamable HTTP MCP client that supports `Authorization: Bearer <token>`. The separate preview and published origins default to `dev.localhost:8080` and `apps.localhost:8080`. Loopback HTTP is for local testing, not phone access.

## Try the three-city clock

1. Call `create_app` with `{"name":"Three city clock","slug":"clock"}`.
2. Call `write_file` with `app_id: "clock"`, `path: "index.html"`, and the entire contents of [examples/clock.html](examples/clock.html). Open the development URL returned in step 1.
3. Use `read_file`, then call `write_file` again with a changed heading or color. The open development tab should reload automatically. `list_files` and `delete_file` also operate on development files.
4. Call `publish_app`. Open the published URL, then use Safari's **Add to Home Screen** on the HTTPS version. Confirm further development edits are not reflected on that URL until another publish.

Paths are relative to the app. Use relative HTML asset links such as `assets/style.css`, not root-relative paths. Files are UTF-8 and limited to 1 MiB each, 128 files per app. Use one Vibehosting process per data volume. The data volume stores editable files and the active snapshot; publication swaps which complete snapshot is served and does not retain user-visible history.

## Expose it through Cloudflare Tunnel

1. For a remotely managed tunnel, add three public hostnames, one for each origin, pointing to **http://vibehosting:8080**. Preserve each incoming Host header, or set the exact corresponding public hostname in the route's HTTP Host Header override.
2. Set the matching three HTTPS origins in `.env` (for example `https://mcp.example.com`, `https://dev.example.com`, `https://apps.example.com`) and add the tunnel token to `CLOUDFLARE_TUNNEL_TOKEN`.
3. Run `docker compose --profile tunnel up --build -d`. Check that the tunnel passes SSE promptly and configure any edge cache rules to bypass the development site.
4. Try a bearer-capable MCP client against `https://mcp.example.com/mcp`. Clients that only support OAuth need a compatible front end or client-side bridge; the server doesn't implement OAuth.

The MCP host requires a separate high-entropy bearer token and rejects unexpected browser origins. Never put the token in app content or commit `.env`. Dev and published pages are public unless you add access controls at the edge; protect the development hostname with Cloudflare Access if previews should be private. Only serve trusted app code: apps share an origin within each environment. Keep admin tools and sensitive cookies off those origins. No Cloudflare account, DNS, or tunnel changes are required to run locally.

## Tests

`go test ./...` runs a real local MCP session and checks bearer and Origin rejection, app creation and editing, traversal rejection, SSE updates, manifest generation, publish isolation, and persistence across reopen.
