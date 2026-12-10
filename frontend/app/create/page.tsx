import type { Metadata } from 'next'
import { CreateShareFlow } from '@/features/create/create-share-flow'

export const metadata: Metadata = {
  title: 'Send',
  description: 'Share files and notes with a link, QR code, and access code.',
}

export default function CreatePage() {
  return <CreateShareFlow />
}
