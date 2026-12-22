# pr-slicing Rules

Keep every pull request focused on one cohesive domain slice.

## Requirements

- Scope each pull request to one domain instead of bundling unrelated subsystems.
- Land shared stateful primitives, schemas, and public contracts in their own foundation slice before consumer migrations.
- Run parallel slices only when their touched files and runtime contracts are completely disjoint.
- Split a branch before opening a pull request when it touches multiple independent domains or mixes refactoring with feature delivery.
