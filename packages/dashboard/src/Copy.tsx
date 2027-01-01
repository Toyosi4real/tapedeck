import { useEffect, useState } from 'react';

/** Copies a text and says so for a moment, or says that the browser did not allow it. `of` tells those who only hear the button what it copies. */
export function CopyButton({ text, label, of }: { text: string; label: string; of?: string }) {
  const [said, setSaid] = useState('');
  useEffect(() => {
    if (!said) return;
    const timer = setTimeout(() => setSaid(''), 2000);
    return () => clearTimeout(timer);
  }, [said]);
  return <button onClick={() => navigator.clipboard.writeText(text).then(() => setSaid('Copied'), () => setSaid('Not allowed'))}><span aria-live="polite">{said || label}{of && !said && <span className="heard"> {of}</span>}</span></button>;
}
