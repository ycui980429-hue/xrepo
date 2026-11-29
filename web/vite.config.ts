import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";

// 开发模式经 proxy 直连本机服务端，无需登录流程即可调试全部接口。
export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: { alias: { "@": "/src" } },
  build: { outDir: "dist", emptyOutDir: true },
  server: {
    proxy: {
      "/api": { target: "http://127.0.0.1:23567", changeOrigin: true },
      "/v2": { target: "http://127.0.0.1:23567", changeOrigin: true },
    },
  },
});
