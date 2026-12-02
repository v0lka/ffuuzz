// Shared boundary checks accept unknown extra fields for forward compatibility.
export type Check<T = unknown> = ((value: unknown) => value is T) & { normalize?: (value: unknown) => unknown };
export const text: Check<string> = (value) => typeof value === "string";
export const nonempty: Check<string> = (value): value is string => text(value) && value.length > 0;
export const boolean: Check<boolean> = (value) => typeof value === "boolean";
export const finite: Check<number> = (value): value is number => typeof value === "number" && Number.isFinite(value);
export const nonnegative: Check<number> = (value): value is number => finite(value) && value >= 0;
export const integer: Check<number> = (value): value is number =>
    typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
export const timestamp: Check<string> = (value): value is string => text(value) && Number.isFinite(Date.parse(value));
const normalize = (check: Check, value: unknown): unknown => (check.normalize ? check.normalize(value) : value);
const normalized = <T>(check: Check<T>, convert: (value: unknown) => unknown): Check<T> =>
    Object.assign(check, { normalize: convert });
export const refine = <T>(check: Check<T>, condition: (value: T) => boolean): Check<T> =>
    normalized(
        (value): value is T => check(value) && condition(value),
        (value) => normalize(check, value),
    );
// Explicitly nullable optional legacy fields become absent in the UI projection.
export const optional = <T>(check: Check<T>): Check<Exclude<T, null> | undefined> =>
    normalized(
        (value): value is Exclude<T, null> | undefined => value === undefined || (value !== null && check(value)),
        (value) => (value === null && check(null) ? undefined : normalize(check, value)),
    );
export const nullable = <T>(check: Check<T>): Check<T | null> =>
    normalized(
        (value): value is T | null => value === null || check(value),
        (value) => (value === null ? null : normalize(check, value)),
    );
export const oneOf =
    <const T extends readonly unknown[]>(...values: T): Check<T[number]> =>
    (value): value is T[number] =>
        values.includes(value);
export const array = <T>(check: Check<T>): Check<T[]> =>
    normalized(
        (value): value is T[] => Array.isArray(value) && value.every(check),
        (value) => (Array.isArray(value) ? value.map((item) => normalize(check, item)) : value),
    );
export const arrayOrEmpty = <T>(check: Check<T>): Check<T[]> => {
    const list = array(check);
    return normalized(
        (value): value is T[] => list(value),
        (value) => (value === null ? [] : normalize(list, value)),
    );
};
export const lazy = <T>(build: () => Check<T>): Check<T> =>
    normalized(
        (value): value is T => build()(value),
        (value) => normalize(build(), value),
    );
export const record = <T>(check: Check<T>): Check<Record<string, T>> =>
    normalized(
        (value): value is Record<string, T> => isObject(value) && Object.values(value).every(check),
        (value) =>
            isObject(value)
                ? Object.fromEntries(Object.entries(value).map(([key, item]) => [key, normalize(check, item)]))
                : value,
    );
export function isObject(value: unknown): value is Record<string, unknown> {
    return value !== null && typeof value === "object" && !Array.isArray(value);
}
type Checked<C> = C extends Check<infer T> ? T : never;
type ObjectShape<S extends Record<string, Check>> = {
    [K in keyof S as undefined extends Checked<S[K]> ? never : K]: Checked<S[K]>;
} & { [K in keyof S as undefined extends Checked<S[K]> ? K : never]?: Checked<S[K]> };
export const object = <S extends Record<string, Check>>(fields: S): Check<ObjectShape<S>> =>
    normalized(
        (value): value is ObjectShape<S> =>
            isObject(value) && Object.entries(fields).every(([key, check]) => check(value[key])),
        (value) =>
            isObject(value)
                ? Object.fromEntries(
                      Object.entries(value).map(([key, item]) => [
                          key,
                          fields[key] ? normalize(fields[key], item) : item,
                      ]),
                  )
                : value,
    );
type Words<S extends string> = S extends `${infer First} ${infer Rest}` ? First | Words<Rest> : S;
export function fields<S extends string, T>(names: S, check: Check<T>): { [K in Words<S>]: Check<T> } {
    // Object.fromEntries cannot preserve literal keys, so the assertion stays here.
    return Object.fromEntries(names.split(" ").map((key) => [key, check])) as { [K in Words<S>]: Check<T> };
}
export const keyOf =
    <T extends object>(value: T): Check<keyof T & string> =>
    (key): key is keyof T & string =>
        typeof key === "string" && Object.prototype.hasOwnProperty.call(value, key);

// Every decoder checks unknown JSON before assigning its application type.
export function decoder<T>(name: string, check: Check<T>): (value: unknown) => T {
    return (value) => {
        value = normalize(check, value);
        if (!check(value)) throw new Error(`The server returned an invalid ${name} response.`);
        return value;
    };
}
export const listDecoder = <T>(name: string, check: Check<T>) => {
    const read = decoder<T[]>(name, array(check));
    // Legacy list endpoints can return null in addition to an empty HTTP 204 page.
    return (value: unknown): T[] => (value === null || value === undefined ? [] : read(value));
};
