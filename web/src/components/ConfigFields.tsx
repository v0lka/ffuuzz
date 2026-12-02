interface FieldProps {
    label: string;
    helper?: string;
    error?: string;
    children: React.ReactNode;
}

export function ConfigField({ label, helper, error, children }: FieldProps) {
    return (
        <div className="form-control w-full min-w-0">
            <label className="ff-field-label py-1 flex flex-col items-start gap-1 whitespace-normal">
                <span className="label-text">{label}</span>
                {helper && <span className="ff-field-help text-xs">{helper}</span>}
            </label>
            {children}
            {error && <span className="text-error text-xs mt-1">{error}</span>}
        </div>
    );
}

export function TextField({
    value,
    onChange,
    onBlur,
    placeholder,
    error,
    label,
    required,
}: {
    value: string;
    onChange: (v: string) => void;
    onBlur?: () => void;
    placeholder?: string;
    error?: string;
    label?: string;
    required?: boolean;
}) {
    return (
        <input
            type="text"
            aria-label={label}
            aria-invalid={!!error}
            required={required}
            className={`input input-bordered w-full ${error ? "input-error" : ""}`}
            value={value}
            onChange={(e) => onChange(e.target.value)}
            onBlur={onBlur}
            placeholder={placeholder}
        />
    );
}

export function PasswordField({
    value,
    onChange,
    onBlur,
    error,
    apiKeySet,
    disabled = false,
    optional = false,
}: {
    value: string;
    onChange: (v: string) => void;
    onBlur?: () => void;
    error?: string;
    apiKeySet: boolean;
    disabled?: boolean;
    optional?: boolean;
}) {
    return (
        <input
            type="password"
            disabled={disabled}
            aria-label="LLM API key"
            aria-invalid={!!error}
            autoComplete="off"
            className={`input input-bordered w-full ${error ? "input-error" : ""}`}
            value={value}
            onChange={(e) => onChange(e.target.value)}
            onBlur={onBlur}
            placeholder={
                apiKeySet ? "Key is set (enter new value to change)" : optional ? "Optional API key" : "Enter API key"
            }
        />
    );
}

export function NumberField({
    label,
    value,
    onChange,
    onBlur,
    error,
    min,
    max,
}: {
    label?: string;
    value: number;
    onChange: (v: number) => void;
    onBlur?: () => void;
    error?: string;
    min?: number;
    max?: number;
}) {
    return (
        <input
            type="number"
            aria-label={label}
            aria-invalid={!!error}
            className={`input input-bordered w-40 ${error ? "input-error" : ""}`}
            value={value}
            min={min}
            max={max}
            onChange={(e) => onChange(Number(e.target.value))}
            onBlur={onBlur}
        />
    );
}

export function ToggleField({
    checked,
    onChange,
    label,
}: {
    checked: boolean;
    onChange: (v: boolean) => void;
    label?: string;
}) {
    return (
        <input
            type="checkbox"
            aria-label={label}
            className="toggle toggle-sm"
            checked={checked}
            onChange={(e) => onChange(e.target.checked)}
        />
    );
}

export function SelectField({
    value,
    onChange,
    onBlur,
    options,
    error,
    placeholder,
    label,
}: {
    value: string;
    onChange: (v: string) => void;
    onBlur?: () => void;
    options: { value: string; label: string; disabled?: boolean }[];
    error?: string;
    placeholder?: string;
    label?: string;
}) {
    return (
        <select
            aria-label={label}
            aria-invalid={!!error}
            className={`select select-bordered w-full max-w-xs ${error ? "select-error" : ""}`}
            value={value}
            onChange={(e) => onChange(e.target.value)}
            onBlur={onBlur}
        >
            {placeholder && <option value="">{placeholder}</option>}
            {options.map((opt) => (
                <option key={opt.value} value={opt.value} disabled={opt.disabled}>
                    {opt.label}
                </option>
            ))}
        </select>
    );
}

export function ConfigSection({ title, children }: { title: string; children: React.ReactNode }) {
    return (
        <div className="card bg-base-200">
            <div className="card-body p-4 md:p-5 grid gap-4 xl:grid-cols-[10rem_minmax(0,1fr)]">
                <h2 className="card-title text-lg self-start">{title}</h2>
                <div className="grid grid-cols-1 md:grid-cols-2 gap-4">{children}</div>
            </div>
        </div>
    );
}
