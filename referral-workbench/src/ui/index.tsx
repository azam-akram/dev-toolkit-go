// Small presentational components shared by the workbench screens. Styles are in ui.css.
import { useId } from 'react';
import type { ComponentPropsWithoutRef, ReactNode } from 'react';

const classes = (...names: (string | false | undefined)[]) => names.filter(Boolean).join(' ');

type ButtonProps = ComponentPropsWithoutRef<'button'> & { variant?: 'primary' | 'secondary' };

export function Button({ variant = 'primary', className, type = 'button', ...rest }: ButtonProps) {
  return <button type={type} className={classes('btn', `btn-${variant}`, className)} {...rest} />;
}

export function Panel({ title, className, children, ...rest }: ComponentPropsWithoutRef<'section'> & { title?: string }) {
  return (
    <section className={classes('panel', className)} {...rest}>
      {title && <h2>{title}</h2>}
      {children}
    </section>
  );
}

export function Badge({ tone = 'neutral', children }: { tone?: 'neutral' | 'success' | 'warning'; children: ReactNode }) {
  return <span className={classes('badge', `badge-${tone}`)}>{children}</span>;
}

// Errors interrupt a screen reader; other notices wait their turn.
export function Notice({ kind = 'info', children }: { kind?: 'info' | 'error'; children: ReactNode }) {
  return (
    <div className={classes('notice', `notice-${kind}`)} role={kind === 'error' ? 'alert' : 'status'}>
      {children}
    </div>
  );
}

// Field ties a visible label to its control.
function Field({ label, id, children }: { label: string; id?: string; children: (id: string) => ReactNode }) {
  const generated = useId();
  const controlId = id ?? generated;
  return (
    <div className="field">
      <label htmlFor={controlId}>{label}</label>
      {children(controlId)}
    </div>
  );
}

export function Input({ label, id, ...rest }: ComponentPropsWithoutRef<'input'> & { label: string }) {
  return (
    <Field label={label} id={id}>
      {controlId => <input {...rest} id={controlId} />}
    </Field>
  );
}

export function Select({ label, id, ...rest }: ComponentPropsWithoutRef<'select'> & { label: string }) {
  return (
    <Field label={label} id={id}>
      {controlId => <select {...rest} id={controlId} />}
    </Field>
  );
}

export function TextArea({ label, id, ...rest }: ComponentPropsWithoutRef<'textarea'> & { label: string }) {
  return (
    <Field label={label} id={id}>
      {controlId => <textarea {...rest} id={controlId} />}
    </Field>
  );
}

// The caption names the table for screen readers without showing it.
export function Table({ caption, children }: { caption: string; children: ReactNode }) {
  return (
    <div className="table-wrap">
      <table>
        <caption className="sr-only">{caption}</caption>
        {children}
      </table>
    </div>
  );
}

export function EmptyState({ title, children }: { title: string; children?: ReactNode }) {
  return (
    <div className="empty">
      <h3>{title}</h3>
      {children && <p>{children}</p>}
    </div>
  );
}

export function Loading({ children = 'Loading…' }: { children?: ReactNode }) {
  return (
    <p className="loading" role="status">
      {children}
    </p>
  );
}
