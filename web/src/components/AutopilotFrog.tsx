import analyzingIcon from "@/assets/lemur-analyzing.svg";
import errorIcon from "@/assets/lemur-error.svg";
import type { AutopilotRoleID, RoleState } from "@/utils/autopilotRoles";

// Shared character in the designer's original colors. Part markers avoid duplicate SVG IDs.
export function AutopilotFrog({
    role,
    state = "waiting",
    animate = true,
    className,
}: {
    role?: AutopilotRoleID;
    state?: RoleState;
    animate?: boolean;
    className?: string;
}) {
    const analyzing = state === "working" && animate;
    const failed = state === "failed";
    return (
        <svg
            viewBox="0 0 512 512"
            fill="none"
            className={className}
            aria-hidden="true"
            focusable="false"
            data-frog-role={role}
            data-avatar-state={state}
        >
            {analyzing && (
                <image
                    href={analyzingIcon}
                    width="512"
                    height="512"
                    className="motion-reduce:hidden"
                    data-avatar-animation="analyzing"
                />
            )}
            {failed && <image href={errorIcon} width="512" height="512" data-avatar-variant="failed" />}
            <g data-avatar-base="" className={failed ? "hidden" : analyzing ? "motion-safe:hidden" : undefined}>
                <g data-part="ears">
                    <g data-part="ear-left">
                        <path
                            data-part="ear-left-outline"
                            fill="#291918"
                            d="M17 103 40 96 222 211 181 273 130 305 84 268 39 184 13 123Z"
                        />
                        <path
                            data-part="ear-left-interior"
                            fill="#5C4D4C"
                            d="M30 113 42 110 201 212 132 285 95 255 53 177Z"
                        />
                        <path
                            data-part="ear-left-inner-fold"
                            fill="#291918"
                            d="M58 142 154 205 143 250 132 274 111 229Z"
                        />
                    </g>
                    <g data-part="ear-right">
                        <path
                            data-part="ear-right-outline"
                            fill="#291918"
                            d="M495 103 472 96 290 211 331 273 382 305 428 268 473 184 499 123Z"
                        />
                        <path
                            data-part="ear-right-interior"
                            fill="#5C4D4C"
                            d="M482 113 470 110 311 212 380 285 417 255 459 177Z"
                        />
                        <path
                            data-part="ear-right-inner-fold"
                            fill="#291918"
                            d="M454 142 358 205 369 250 380 274 401 229Z"
                        />
                    </g>
                </g>
                <g data-part="head">
                    <path
                        data-part="head-outline"
                        fill="#291918"
                        d="M115 162 216 213 235 209 231 185 252 204 260 204 281 185 277 209 296 213 397 162 377 232 396 274 383 297 398 315 383 319 405 337 377 343 365 377 344 365 291 402 271 414 241 414 221 402 168 365 147 377 135 343 107 337 129 319 114 315 129 297 116 274 135 232Z"
                    />
                    <path
                        data-part="head-fur"
                        fill="#E9D5C0"
                        d="M128 178 214 222 243 215 242 205 250 213 262 213 270 205 269 215 298 222 384 178 368 232 386 273 374 298 383 311 369 316 386 332 371 335 361 363 344 353 285 394 267 406 245 406 227 394 168 353 151 363 141 335 126 332 143 316 129 311 138 298 126 273 144 232Z"
                    />
                    <path data-part="ear-left-fur" fill="#FCF9EC" d="M128 178 207 220 173 245 145 275 144 232Z" />
                    <path data-part="ear-right-fur" fill="#FCF9EC" d="M384 178 305 220 339 245 367 275 368 232Z" />
                    <path data-part="ear-left-fur-tuft-upper" fill="#E9D5C0" d="M136 205 122 200 143 227Z" />
                    <path data-part="ear-left-fur-tuft-lower" fill="#E9D5C0" d="M144 236 129 232 145 259Z" />
                    <path data-part="ear-right-fur-tuft-upper" fill="#E9D5C0" d="M376 205 390 200 369 227Z" />
                    <path data-part="ear-right-fur-tuft-lower" fill="#E9D5C0" d="M368 236 383 232 367 259Z" />
                    <path
                        data-part="muzzle"
                        fill="#FCF9EC"
                        d="M174 325 199 334 231 345 245 358 256 363 267 358 281 345 313 334 338 325 311 363 276 397 256 405 236 397 201 363Z"
                    />
                    <path
                        data-part="cheek-left-patch"
                        fill="#5C4D4C"
                        d="M157 299 179 309 180 324 161 332 151 327 152 311Z"
                    />
                    <path
                        data-part="cheek-right-patch"
                        fill="#5C4D4C"
                        d="M355 299 333 309 332 324 351 332 361 327 360 311Z"
                    />
                </g>
                <g data-part="eye-left">
                    <path
                        data-part="eye-left-mask"
                        fill="#291918"
                        d="M201 236 223 243 242 261 250 284 246 307 229 325 201 333 176 325 157 308 151 284 159 261 178 243Z"
                    />
                    <circle data-part="eye-left-iris-rim" cx="201" cy="287" r="32" fill="#FC7C01" />
                    <circle data-part="eye-left-iris" cx="201" cy="287" r="26" fill="#FCC901" />
                    <path data-part="eye-left-highlight" fill="#FCF9EC" d="M191 277H199V285H191Z" />
                </g>
                <g data-part="eye-right">
                    <path
                        data-part="eye-right-mask"
                        fill="#291918"
                        d="M310 236 288 243 269 261 261 284 265 307 282 325 310 333 335 325 354 308 360 284 352 261 333 243Z"
                    />
                    <circle data-part="eye-right-iris-rim" cx="310" cy="287" r="32" fill="#FC7C01" />
                    <circle data-part="eye-right-iris" cx="310" cy="287" r="26" fill="#FCC901" />
                    <path data-part="eye-right-highlight" fill="#FCF9EC" d="M300 277H308V285H300Z" />
                </g>
                <g data-part="pupil-left">
                    <circle data-part="pupil-left-shape" cx="201" cy="287" r="7" fill="#070707" />
                </g>
                <g data-part="pupil-right">
                    <circle data-part="pupil-right-shape" cx="310" cy="287" r="7" fill="#070707" />
                </g>
                <g data-part="nose">
                    <path data-part="nose-shape" fill="#070707" d="M243 340H269L267 348 260 355H252L245 348Z" />
                </g>
                <g data-part="mouth">
                    <path data-part="mouth-stem" fill="#070707" d="M254.5 352H257.5V382H254.5Z" />
                    <path
                        data-part="mouth-smile"
                        fill="#070707"
                        d="M234 373Q256 389 278 373L278 377Q256 394 234 377Z"
                    />
                </g>
            </g>
        </svg>
    );
}
