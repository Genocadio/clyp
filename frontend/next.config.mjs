/** @type {import('next').NextConfig} */
const nextConfig = {
  typescript: {
    ignoreBuildErrors: true,
  },
  images: {
    unoptimized: true,
  },
  async headers() {
    return [
      {
        source: '/:path*',
        headers: [
          { key: 'X-Content-Type-Options', value: 'nosniff' },
          { key: 'Referrer-Policy', value: 'strict-origin-when-cross-origin' },
          { key: 'X-Frame-Options', value: 'SAMEORIGIN' },
          { key: 'Permissions-Policy', value: 'camera=(), microphone=(), geolocation=()' },
        ],
      },
      {
        source: '/clyp-config.json',
        headers: [{ key: 'Cache-Control', value: 'no-cache' }],
      },
    ]
  },
  async rewrites() {
    if (process.env.NODE_ENV !== 'development') return []
    const backend = (process.env.CLYP_DEV_API_ORIGIN ?? 'http://127.0.0.1:8080').replace(/\/$/, '')
    return [
      { source: '/healthz', destination: `${backend}/healthz` },
      { source: '/readyz', destination: `${backend}/readyz` },
      { source: '/metrics', destination: `${backend}/metrics` },
      { source: '/v1/:path*', destination: `${backend}/v1/:path*` },
    ]
  },
}

export default nextConfig
