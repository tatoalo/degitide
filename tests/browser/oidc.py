"""Drive the two HTTPS sites started by TestOIDCBrowser."""
import asyncio
import sys

from patchright.async_api import async_playwright, expect


async def exercise(origin):
    async with async_playwright() as playwright:
        browser = await playwright.chromium.launch(headless=True)
        page = await browser.new_page(ignore_https_errors=True, viewport={"width": 320, "height": 700})
        await page.goto(origin)
        await expect(page).to_have_url(origin + "/login")
        await expect(page.locator("#password")).to_have_count(0)
        await page.get_by_role("link", name="Sign in with OpenID Connect").click()
        await page.get_by_role("link", name="Approve").click()
        await expect(page).to_have_url(origin + "/")
        await expect(page.locator("#accountName")).to_have_text("Main account")
        await page.get_by_role("button", name="Sign out").click()
        await expect(page).to_have_url(origin + "/login")
        assert (await page.request.get(origin + "/api/accounts")).status == 401
        await browser.close()


if __name__ == "__main__":
    asyncio.run(exercise(sys.argv[1]))
