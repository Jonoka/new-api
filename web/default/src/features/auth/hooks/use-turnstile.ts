/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { useCallback, useEffect, useRef, useState } from 'react'
import i18next from 'i18next'
import { toast } from 'sonner'
import { useStatus } from '@/hooks/use-status'

/**
 * Hook for managing Turnstile verification
 */
export function useTurnstile() {
  const { status } = useStatus()
  const isTurnstileEnabled =
    status?.turnstile_check ?? status?.data?.turnstile_check ?? false
  const siteKey =
    status?.turnstile_site_key ?? status?.data?.turnstile_site_key ?? ''
  const token = useRef('')
  const [ready, setReady] = useState(false)
  const [turnstileWidgetKey, refresh] = useState(0)
  const onVerify = useCallback((value: string) => {
    token.current = value
    setReady(Boolean(value))
  }, [])
  const clearToken = useCallback(() => onVerify(''), [onVerify])
  useEffect(() => {
    clearToken()
  }, [isTurnstileEnabled, siteKey, clearToken])

  // Claim synchronously so two actions in the same render cannot reuse a token.
  const consumeTurnstileToken = (): string | null => {
    if (!isTurnstileEnabled) return ''
    const value = token.current
    if (!siteKey || !value) {
      toast.info(
        i18next.t('Please wait a moment, human check is initializing...')
      )
      return null
    }
    clearToken()
    refresh((current) => current + 1)
    return value
  }

  return {
    isTurnstileEnabled,
    turnstileReady: !isTurnstileEnabled || (Boolean(siteKey) && ready),
    turnstileWidgetKey,
    turnstileProps: { siteKey, onVerify, onExpire: clearToken },
    consumeTurnstileToken,
  }
}
