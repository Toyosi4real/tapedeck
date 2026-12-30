import { useEffect, useState } from 'react';

/** Copies a text and says so for a moment, or says that the browser did not allow it. */
export function CopyButton({ text, label }: { text: string; label: string }) {
  const [said, setSaid] = useState('');
  useEffect(() => {
    if (!said) return;
    const timer = setTimeout(() => setSaid(''), 2000);
    return () => clearTimeout(timer);
  }, [said]);
  return <button onClick={() => navigator.clipboard.writeText(text).then(() => setSaid('Copied'), () => setSaid('Not allowed'))}><span aria-live="polite">{said || label}</span></button>;
}
