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
    proxy: {
      '/syncvault.v1.': api,
      '/healthz': api,
      '/readyz': api,
      '/s/': api, // public links are served by the API server
      // Chunk PUT/GET via presigned URLs, signed for Host localhost:5173. The string shorthand would
      // set changeOrigin and rewrite Host, breaking the signature (SignatureDoesNotMatch).
      '/syncvault-chunks': {
        target: 'http://localhost:8333',
        changeOrigin: false,
      },
    },
  },
})
