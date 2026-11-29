# Cloudflare Tunnel Quickstart ($0 Live Demo)

Expose your local Crestrel Go gateway (`http://127.0.0.1:8080`) securely to the static Next.js DAG Trace Viewer hosted on Vercel or Cloudflare Pages:

1. Start Postgres, Redis, local `llama.cpp` (`make llama`), and the Go gateway (`make gateway`).
2. Start a temporary Cloudflare Quick Tunnel:
   ```bash
   ./scripts/tunnel.sh
   ```
3. Copy the printed `https://<random-id>.trycloudflare.com` URL and paste it into the endpoint input in the Crestrel Web Viewer header, then click **Connect**.
4. For a persistent custom hostname (`crestrel-demo.yourdomain.com`), create a named tunnel with `cloudflared tunnel create crestrel` and route traffic to `http://127.0.0.1:8080`.
