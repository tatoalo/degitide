"""Check the embedded dashboard and offline launch against a temporary server."""
import asyncio
import os
from pathlib import Path
import socket
import tempfile

from patchright.async_api import async_playwright, expect


async def exercise(browser, origin):
    page = await browser.new_page(viewport={"width": 390, "height": 844}, is_mobile=True, has_touch=True)
    errors = []
    page.on("pageerror", lambda error: errors.append(str(error)))
    await page.goto(origin)
    await expect(page).to_have_url(origin + "/setup")
    async with asyncio.timeout(10):
        await page.evaluate("navigator.serviceWorker.ready.then(() => true)", isolated_context=False)
    session = await page.context.new_cdp_session(page)
    manifest = await session.send("Page.getAppManifest")
    assert not manifest["errors"], manifest["errors"]
    assert manifest["url"] == origin + "/manifest.webmanifest"
    install = await session.send("Page.getInstallabilityErrors")
    assert not install["installabilityErrors"], install
    await page.locator("#username").fill("test-owner")
    for field in ("password", "password_confirm"):
        await page.locator("#" + field).fill("temporary test password")
    await page.locator('button[type="submit"]').click()
    await expect(page).to_have_url(origin + "/")
    assert await page.evaluate("!!navigator.serviceWorker.controller", isolated_context=False)
    await expect(page.locator("#accountName")).to_have_text("Main account")
    for width in (320, 390, 540, 768):
        await page.set_viewport_size({"width": width, "height": 740})
        for view in ("holdings", "transactions", "simulator", "accounts", "overview"):
            tab = page.locator(f'#appNav [data-view="{view}"]')
            await tab.click()
            await expect(tab).to_have_attribute("aria-current", "page")
            assert await page.evaluate("document.documentElement.scrollWidth <= innerWidth"), (view, width)
            assert await page.locator("#appNav").evaluate("nav => nav.scrollWidth <= nav.clientWidth"), (view, width)
            if width <= 540:
                assert (await tab.bounding_box())["height"] >= 44

    await page.context.set_offline(True)
    await expect(page.locator("#offlineNotice")).to_be_visible()
    await expect(page.locator("#pullButton")).to_be_disabled()
    await page.context.set_offline(False)
    await expect(page.locator("#offlineNotice")).to_be_hidden()
    await expect(page.locator("#pullButton")).to_be_enabled()
    await page.context.set_offline(True)
    await page.reload()
    await expect(page.get_by_role("heading")).to_have_text("Can’t reach your server")
    assert await page.evaluate("caches.keys()") == []
    await page.context.set_offline(False)
    await page.get_by_role("link", name="Try again").click()
    await expect(page.locator("#accountName")).to_have_text("Main account")
    await page.get_by_role("button", name="Sign out").click()
    await expect(page).to_have_url(origin + "/login")
    await page.goto(origin)
    await expect(page).to_have_url(origin + "/login")
    assert (await page.request.get(origin + "/api/status")).status == 401
    assert not errors, errors
    await page.close()


async def main():
    with tempfile.TemporaryDirectory() as directory:
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        env = {key: value for key, value in os.environ.items() if not key.startswith("DEGITIDE_")}
        env.update(DEGITIDE_PORT=str(port), DEGITIDE_DB=str(Path(directory) / "test.db"),
                   DEGITIDE_WORKER_URL="http://127.0.0.1:0", DEGITIDE_API_TOKEN="test-only")
        server = await asyncio.create_subprocess_exec("./bin/degitide", env=env)
        try:
            async with asyncio.timeout(10):
                while server.returncode is None:
                    try:
                        _, writer = await asyncio.open_connection("127.0.0.1", port)
                        writer.close()
                        await writer.wait_closed()
                        break
                    except ConnectionRefusedError:
                        await asyncio.sleep(0.05)
                else:
                    raise RuntimeError("Temporary dashboard server failed to start")
            async with async_playwright() as p:
                browser = await p.chromium.launch(headless=True)
                await exercise(browser, f"http://127.0.0.1:{port}")
                await browser.close()
        finally:
            if server.returncode is None:
                server.terminate()
            await server.wait()
    print("Manifest, mobile navigation, offline launch and reconnect passed")


if __name__ == "__main__":
    asyncio.run(main())
