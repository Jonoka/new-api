/*
Copyright (C) 2025 QuantumNous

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

import React, { useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import Turnstile from 'react-turnstile';

export function useAccountTurnstile(enabled, sitekey) {
  const { t } = useTranslation();
  const token = useRef('');
  const [ready, setReady] = useState(false);
  const [generation, refresh] = useState(0);
  const [failed, setFailed] = useState(false);

  const clear = () => {
    token.current = '';
    setReady(false);
  };
  useEffect(() => {
    clear();
    setFailed(false);
  }, [enabled, sitekey]);

  const consume = () => {
    if (!enabled) return '';
    if (!token.current || !sitekey) return null;
    const value = token.current;
    clear();
    refresh((key) => key + 1);
    return value;
  };

  let widget = null;
  if (enabled && !sitekey) {
    widget = <span role='alert'>{t('Turnstile is enabled but site key is empty.')}</span>;
  } else if (enabled && failed) {
    widget = (
      <button type='button' onClick={() => setFailed(false)}>
        {t('重试')}
      </button>
    );
  } else if (enabled) {
    widget = (
      <Turnstile
        key={generation}
        sitekey={sitekey}
        onVerify={(value) => {
          token.current = value;
          setReady(Boolean(value));
        }}
        refreshExpired='auto'
        onExpire={clear}
        onTimeout={clear}
        onError={() => {
          clear();
          setFailed(true);
        }}
      />
    );
  }
  return { consume, ready: !enabled || ready, widget };
}
