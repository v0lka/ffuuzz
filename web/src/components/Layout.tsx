import { Link, NavLink, Outlet, useLocation } from "react-router-dom";
import { Suspense, useEffect, useState } from "react";
import { LoadingSpinner } from "./LoadingSpinner";
import {
    LayoutDashboard,
    Disc3,
    Rocket,
    AlertTriangle,
    Settings,
    Sun,
    Moon,
    Bot,
    MousePointer2,
    Route,
    FileUp,
    Network,
    Sparkles,
    SlidersHorizontal,
    FolderOpen,
} from "lucide-react";
import { useAPIAuthRequired } from "@/api/access";
import { isDesktop } from "@/desktop";
import { APIAccess } from "./APIAccess";
import { NotificationControls } from "./NotificationControls";
import { ApplicationActivity } from "./ApplicationActivity";
import { ObservedActivityProvider } from "@/hooks/observedActivity";
import { trafficWorkspace } from "@/utils/trafficWorkspace";
import { useSectionScroll } from "@/hooks/useSectionScroll";

const primaryItems = [
    { section: "traffic", to: "/recordings", grpcTo: "/grpc/recordings", icon: Disc3, label: "Traffic" },
    { section: "campaigns", to: "/campaigns", grpcTo: "/grpc/campaigns", icon: Rocket, label: "Campaigns" },
    { section: "findings", to: "/findings", grpcTo: "/grpc/findings", icon: AlertTriangle, label: "Findings" },
    { section: "autopilot", to: "/autopilot", grpcTo: "/autopilot", icon: Bot, label: "Autopilot" },
] as const;

const secondaryItems = [
    { to: "/", icon: LayoutDashboard, label: "Overview" },
    { to: "/findings", icon: AlertTriangle, label: "Findings" },
    { to: "/config", icon: Settings, label: "Settings" },
];

function ThemeToggle() {
    const [dark, setDark] = useState(true);

    useEffect(() => {
        let current = document.documentElement.getAttribute("data-theme");
        try {
            current = localStorage.getItem("ffuuzz-theme") ?? current;
        } catch {
            /* Storage can be disabled. */
        }
        if (current === "light" || current === "dark") document.documentElement.setAttribute("data-theme", current);
        setDark(current !== "light");
    }, []);

    const toggle = () => {
        const next = dark ? "light" : "dark";
        document.documentElement.setAttribute("data-theme", next);
        try {
            localStorage.setItem("ffuuzz-theme", next);
        } catch {
            /* Theme still works without storage. */
        }
        setDark(!dark);
    };

    return (
        <button type="button" aria-label="Toggle theme" className="ff-theme-toggle" onClick={toggle}>
            {dark ? <Sun size={18} /> : <Moon size={18} />}
        </button>
    );
}

export default function Layout() {
    return (
        <ObservedActivityProvider>
            <LayoutContent />
        </ObservedActivityProvider>
    );
}

function LayoutContent() {
    const { pathname, search } = useLocation();
    const workspace = trafficWorkspace(new URLSearchParams(search));
    const authRequired = useAPIAuthRequired();
    useSectionScroll({ prefix: "main-content", ready: !authRequired, focus: true });
    const grpc = pathname === "/grpc" || pathname.startsWith("/grpc/");

    // Group existing routes by purpose; navigation never rewrites a resource URL.
    const resourcePath = grpc ? pathname.slice(5) : pathname;
    const section = /^\/autopilot(?:\/|$)/.test(pathname)
        ? "autopilot"
        : /^\/campaigns(?:\/|$)/.test(resourcePath)
          ? "campaigns"
          : /^\/findings(?:\/|$)/.test(resourcePath)
            ? "findings"
            : grpc || /^\/(?:recordings|crawl)(?:\/|$)/.test(pathname)
              ? "traffic"
              : undefined;
    const protocolSection = section && section !== "autopilot" ? section : undefined;
    const contextLinks = protocolSection
        ? [
              {
                  to: protocolSection === "traffic" ? "/recordings" : `/${protocolSection}`,
                  label: "HTTP",
                  active: !grpc,
              },
              {
                  to: protocolSection === "traffic" ? "/grpc/recordings" : `/grpc/${protocolSection}`,
                  label: "gRPC",
                  active: grpc,
              },
          ]
        : [];
    const sourceItems = [
        {
            to: "/recordings?capture=browser",
            label: "Browser",
            icon: MousePointer2,
            active: pathname === "/recordings" && workspace === "browser",
        },
        { to: "/crawl", label: "Crawl", icon: Route, active: pathname === "/crawl" },
        {
            to: "/recordings?capture=import",
            label: "Import",
            icon: FileUp,
            active: pathname === "/recordings" && workspace === "import",
        },
        {
            to: "/recordings?capture=proxy",
            label: "Proxy",
            icon: Network,
            active: pathname === "/recordings" && workspace === "proxy",
        },
    ];
    const checkItems = [
        { to: "/autopilot", label: "Autopilot", icon: Sparkles, active: section === "autopilot" },
        { to: "/campaigns", label: "Campaigns", icon: SlidersHorizontal, active: section === "campaigns" },
    ];
    const libraryActive =
        section === "traffic" &&
        (grpc || pathname.startsWith("/recordings/") || (pathname === "/recordings" && workspace === "library"));

    return (
        <div className="ff-app">
            <Link className="ff-skip-link" to={{ pathname, search, hash: "#main-content" }} preventScrollReset>
                Skip to content
            </Link>
            <header className="ff-header">
                <div className="ff-header-inner">
                    <Link to="/" className="ff-brand" aria-label="FFUUZZ overview">
                        <svg
                            className="ff-brand-mark"
                            viewBox="0 0 64 64"
                            fill="none"
                            stroke="currentColor"
                            strokeWidth="1.8"
                            strokeLinecap="round"
                            strokeLinejoin="round"
                            aria-hidden="true"
                            focusable="false"
                        >
                            <path d="M22 26 5 13 3 14 6 25 14 36 16 37 15 41 19 43 22 49 30 54H34L42 49 45 43 49 41 48 37 50 36 58 25 61 14 59 13 42 26 36 28 35 24 32 27 29 24 28 28Z" />
                            <path d="M29 39H35L34 41.5 32 43 30 41.5Z" fill="currentColor" stroke="none" />
                            <path d="M32 43V47M27.5 46Q32 49.5 36.5 46" />
                        </svg>
                        <strong>FFUUZZ</strong>
                    </Link>
                    <Link
                        to={grpc ? "/grpc/recordings" : "/recordings"}
                        aria-current={libraryActive ? "page" : undefined}
                        className={`ff-secondary-link ff-library-link${libraryActive ? " is-active" : ""}`}
                    >
                        <FolderOpen size={16} aria-hidden="true" />
                        Saved requests
                    </Link>
                    <nav aria-label="Application navigation" className="ff-secondary-nav">
                        {secondaryItems.map((item) => {
                            const contextualFindings = item.to === "/findings" && grpc;
                            const to = contextualFindings ? "/grpc/findings" : item.to;
                            const label = contextualFindings ? "Findings · gRPC" : item.label;
                            return (
                                <NavLink
                                    key={item.to}
                                    to={to}
                                    end={item.to === "/"}
                                    aria-label={label}
                                    title={label}
                                    className={({ isActive }) => `ff-secondary-link${isActive ? " is-active" : ""}`}
                                >
                                    <item.icon size={16} aria-hidden="true" />
                                    <span className="ff-secondary-label">{label}</span>
                                </NavLink>
                            );
                        })}
                    </nav>
                    <div className="ff-header-status">
                        {!authRequired && <ApplicationActivity />}
                        <ThemeToggle />
                    </div>
                </div>
            </header>
            <div className="ff-navigation">
                <div className="ff-workflow-bar">
                    {grpc ? (
                        <nav aria-label="Main workflow" className="ff-primary-nav">
                            {primaryItems.map((item) => (
                                <Link
                                    key={item.section}
                                    to={grpc ? item.grpcTo : item.to}
                                    aria-current={section === item.section ? "page" : undefined}
                                    className={`ff-primary-link${section === item.section ? " is-active" : ""}`}
                                >
                                    <item.icon size={18} aria-hidden="true" />
                                    <span>{item.section === "autopilot" ? "Autopilot · HTTP" : item.label}</span>
                                </Link>
                            ))}
                        </nav>
                    ) : (
                        <nav aria-label="Main workflow" className="ff-mode-nav">
                            <div className="ff-mode-group">
                                <span className="ff-mode-heading">Traffic capture</span>
                                <div className="ff-mode-links">
                                    {sourceItems.map((item) => (
                                        <Link
                                            key={item.to}
                                            to={item.to}
                                            aria-current={item.active ? "page" : undefined}
                                            className={`ff-primary-link${item.active ? " is-active" : ""}`}
                                        >
                                            <item.icon size={17} aria-hidden="true" />
                                            {item.label}
                                        </Link>
                                    ))}
                                </div>
                            </div>
                            <div className="ff-mode-group">
                                <span className="ff-mode-heading">Testing</span>
                                <div className="ff-mode-links">
                                    {checkItems.map((item) => (
                                        <Link
                                            key={item.to}
                                            to={item.to}
                                            aria-current={item.active ? "page" : undefined}
                                            className={`ff-primary-link${item.active ? " is-active" : ""}`}
                                        >
                                            <item.icon size={17} aria-hidden="true" />
                                            {item.label}
                                        </Link>
                                    ))}
                                </div>
                            </div>
                        </nav>
                    )}
                    <div className="ff-utilities">
                        {contextLinks.length > 0 && (
                            <nav aria-label="Section navigation" className="ff-protocol-switch">
                                {contextLinks.map((item) => (
                                    <Link
                                        key={item.to}
                                        to={item.to}
                                        aria-current={item.active ? "page" : undefined}
                                        className={`ff-context-link${item.active ? " is-active" : ""}`}
                                    >
                                        {item.label}
                                    </Link>
                                ))}
                            </nav>
                        )}
                        <APIAccess />
                        {!authRequired && <NotificationControls />}
                    </div>
                </div>
            </div>
            <main id="main-content" tabIndex={-1} className="ff-main">
                {authRequired && (
                    <p role="status" className="ff-workspace">
                        {isDesktop()
                            ? "Reopen FFUUZZ to restore the local connection."
                            : "Verify API access to view this workspace."}
                    </p>
                )}
                <div className={authRequired ? "hidden" : "ff-workspace"} hidden={authRequired}>
                    {/* Preserve drafts and operation owners while access is unavailable. */}
                    <Suspense fallback={<LoadingSpinner />}>
                        <Outlet />
                    </Suspense>
                </div>
            </main>
        </div>
    );
}
