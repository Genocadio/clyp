/** @type {import('next').NextConfig} */
const basePath = process.env.NEXT_PUBLIC_CLYP_BASE_PATH ?? ''
const allowedDevOrigins = (process.env.CLYP_DEV_ALLOWED_ORIGINS ?? '')
  .split(',')
  .map((origin) => origin.trim())
  .filter(Boolean)

if (basePath && !/^\/[A-Za-z0-9._~-]+(?:\/[A-Za-z0-9._~-]+)*$/.test(basePath)) {
  throw new Error('NEXT_PUBLIC_CLYP_BASE_PATH must be an absolute path without a trailing slash.')
}

const nextConfig = {
  output: 'export',
  trailingSlash: true,
  basePath,
  allowedDevOrigins,
  typescript: {
    ignoreBuildErrors: true,
  },
  images: {
    unoptimized: true,
  },
}

export default nextConfig
