import { expect, it } from "vitest";
import { resourceID } from "../client";

it("encodes a resource ID as one path segment without permitting dot traversal", () => {
    const id = "example/../../config?key=value#fragment";
    const path = `/api/v1/recordings/${resourceID(id)}`;
    expect(new URL(path, "https://local.test").pathname).toBe(`/api/v1/recordings/${encodeURIComponent(id)}`);
    expect(new URL(path, "https://local.test").search).toBe("");
    for (const value of ["", ".", ".."]) expect(() => resourceID(value)).toThrow();
});
