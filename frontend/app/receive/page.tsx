import type { Metadata } from 'next'
import { ReceiveFlow } from '@/features/access/receive-flow'

export const metadata: Metadata = {
  title: 'Receive',
  description: 'Enter a code or scan a QR code to receive shared files.',
}

export default function ReceivePage() {
  return <ReceiveFlow />
}
