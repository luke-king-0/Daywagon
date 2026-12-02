## Keeping it simple

Before writing code:
- Find where similar code already lives and follow that pattern. Check ARCHITECTURE.md for "How to add X."
- If there's no obvious home, stop and propose one before writing code. Never invent a new pattern silently.

While writing:
- Write the obvious version. No clever one-liners, metaprogramming, or magic unless the plain version is clearly worse.
- Don't add a new abstraction (interface, base class, factory, generic, config option) until there are three real uses. Duplicating two similar things is fine. A narrow interface can be introduced earlier when a test uses it to replace a real external dependency, such as a payment processor or SMS provider.
- No pass-through layers. Every layer must do real work.
- No handling for cases that can't happen, and no parameters "for later."
- Don't add a dependency for something that takes a few lines of code.
- Keep code next to what uses it. Only put something in utils/helpers/common if it's truly generic.

If a change touches more than 5 files, or forces you to rework an existing abstraction, stop and explain why before continuing. That usually means the structure needs a small fix first, not a workaround.

After writing:
- Delete anything the change made unused.
- If you added a new kind of thing, update ARCHITECTURE.md with where it lives and how to add another.
