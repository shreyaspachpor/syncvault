import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

const api = 'http://localhost:8080'

export default defineConfig({
  plugins: [react(), tailwindcss()],
  server: {
    port: 5173,
    strictPort: true,
    // Same-origin API calls so the HttpOnly refresh cookie works in dev.
    proxy: { '/syncvault.v1.': api, '/healthz': api, '/readyz': api },
  },
})
