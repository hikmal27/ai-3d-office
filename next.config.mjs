/**
 * Backend AI 3D Office (ADR-002). Browser hanya memanggil `/api/v1/*` di origin yang
 * sama; Next meneruskannya ke sini. Phase 1: mock API (`npm run mock:api`). Phase 2+:
 * Go API. Dibaca saat `next dev` / `next build` dimulai — ubah lalu jalankan ulang.
 */
const API_URL = (process.env.API_URL || 'http://127.0.0.1:8080').replace(/\/+$/, '')

/** @type {import('next').NextConfig} */
const nextConfig = {
  async rewrites() {
    return [{ source: '/api/v1/:path*', destination: `${API_URL}/api/v1/:path*` }]
  },
  reactStrictMode: true,
  // three.js ships ESM examples; let Next transpile them for the browser bundle
  transpilePackages: ['three'],
  // Dev (`hermes verify` starts it too) must not share .next with the production
  // build: mixed dev+prod artifacts made `next start` serve 500/404. The dev
  // script pins NODE_ENV=development, so only dev gets its own directory.
  distDir: process.env.NODE_ENV === 'development' ? '.next-dev' : '.next',
}

export default nextConfig
