"""Write the unrecorded attributes of the pinned release's entity classes.

HA keeps the attributes the recorder leaves out of state_attributes on the
entity class (_entity_component_unrecorded_attributes of the domain's base
class plus the integration's _unrecorded_attributes) and hands them to the
state machine with every write (state_info). hago looks them up by platform
and entity domain, so this lists, for every integration hago implements,
the combined set of each entity class its modules define, keyed
"<integration>.<entity domain>", and the domain base classes, keyed by the
domain.

    python unrecorded_cases.py <domains.txt> <out.json>
"""

import importlib
import inspect
import json
import pkgutil
import sys

from homeassistant.helpers.entity import Entity


def combined(cls):
    return sorted(cls._Entity__combined_unrecorded_attributes)


def main():
    domains_txt, out = sys.argv[1:3]
    domains = []
    for line in open(domains_txt):
        line = line.split("#", 1)[0].strip()
        if line:
            domains.append(line)
    domain_set = set(domains)

    # A class belongs to the entity domain of its platform module
    # (mqtt/light.py), else to the domain whose component module defines
    # the first base class it inherits from outside its own integration.
    def entity_domain(cls, integration):
        for base in cls.__mro__:
            parts = base.__module__.split(".")
            if (
                len(parts) >= 3
                and parts[:2] == ["homeassistant", "components"]
                and (len(parts) == 3 or parts[3] == "entity")
                and parts[2] != integration
            ):
                return parts[2]
        return None

    classes = {}  # key -> {class: combined}
    bases = {}
    for integration in domains:
        try:
            pkg = importlib.import_module(f"homeassistant.components.{integration}")
        except Exception:
            continue
        names = [pkg.__name__]
        if hasattr(pkg, "__path__"):
            names += [
                f"{pkg.__name__}.{m.name}"
                for m in pkgutil.iter_modules(pkg.__path__)
                if not m.ispkg
            ]
        for name in names:
            try:
                mod = importlib.import_module(name)
            except Exception:
                continue
            for _, cls in inspect.getmembers(mod, inspect.isclass):
                if cls.__module__ != name or not issubclass(cls, Entity):
                    continue
                leaf = name.split(".")[-1]
                is_base = name in (pkg.__name__, f"{pkg.__name__}.entity")
                # Entities of an integration's own module are of its own
                # domain (input_button's InputButton is a ButtonEntity).
                if is_base:
                    dom = integration
                    if "_entity_component_unrecorded_attributes" in cls.__dict__:
                        # The domain's own base class (LightEntity).
                        bases[integration] = combined(cls)
                elif leaf in domain_set:
                    dom = leaf
                elif (dom := entity_domain(cls, integration)) is None:
                    continue  # a helper base of the integration
                if dom not in domain_set:
                    continue
                classes.setdefault(f"{integration}.{dom}", {})[cls] = combined(cls)

    result = {"domains": dict(sorted(bases.items())), "platforms": {}}
    every = [c for per_class in classes.values() for c in per_class]
    for key in sorted(classes):
        per_class = classes[key]
        # Of a class and the ones derived from it, only the derived ones
        # are entities.
        per_class = {
            c.__qualname__: v
            for c, v in per_class.items()
            if not any(o is not c and issubclass(o, c) for o in every)
        }
        if not per_class:
            continue
        values = {json.dumps(v) for v in per_class.values()}
        if len(values) == 1:
            v = next(iter(per_class.values()))
            if v:
                result["platforms"][key] = v
        else:
            result["platforms"][key] = dict(sorted(per_class.items()))
    with open(out, "w") as f:
        json.dump(result, f, indent=1, sort_keys=False)
        f.write("\n")


main()
