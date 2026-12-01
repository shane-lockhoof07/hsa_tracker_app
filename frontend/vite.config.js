import { defineConfig } from "vite";
import vue from "@vitejs/plugin-vue";
import vuetify from "vite-plugin-vuetify";

export default defineConfig({
  // Served under /hsa so it can share a hostname with other apps behind one
  // ingress. The router and the API client both read BASE_URL.
  base: "/hsa/",
  plugins: [vue(), vuetify({ autoImport: true })],
  server: {
    port: 5173,
    strictPort: true,
    // Same origin in development too: the dev server forwards the API.
    proxy: {
      "/hsa/api": { target: "http://localhost:8080", rewrite: (p) => p.replace(/^\/hsa/, "") },
    },
  },
});
