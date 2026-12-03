import EthLib.Serialization.Ssz
import EthLib.Cryptography.Hash.Keccak

/-!
# Roots and proofs under any compression function

`EthLib.Serialization.Ssz` states merkleization for a `Hasher` and instantiates
it with SHA-256 (`hashTreeRoot`, `nodeRoot`, `buildProof`, `verifyMerkleProof`,
…). The proof walk and the branch verification are written against the SHA-256
instance only, so this file restates them for an explicit hasher, step for
step, with the hasher threaded through. Under SHA-256 the oracle checks these
copies against the originals on every request (`sha256-generic`).
-/

namespace SszSpec

open EthLib.Serialization.Ssz

/-- A hasher that computes its zero subtree roots from the given hash. -/
def hasherOf (hash : ByteArray → ByteArray) : Hasher Id := Hasher.ofHash (m := Id) hash

/-- Ethereum Keccak-256. -/
def keccakHasher : Hasher Id :=
  hasherOf fun msg => ⟨(EthLib.Cryptography.Hash.Keccak.keccak256 msg).toArray⟩

/-- SHA-256 over the two children in swapped order: a synthetic second algorithm. -/
def swappedSha256Hasher : Hasher Id :=
  hasherOf fun msg => EthLib.Cryptography.Hash.Sha256.hash (msg.extract 32 64 ++ msg.extract 0 32)

/-- SHA-256 through the generic path, for checking the copies against the originals. -/
def genericSha256Hasher : Hasher Id := sha256Hasher

section

variable (h : Hasher Id)

/-- The SSZ Merkle root of a value under the hasher. -/
def hashTreeRootH (shape : Desc) (value : Value) : Except Err Bytes :=
  (hashTreeRootM h shape value).run

mutual

/-- `nodeRootAt` with the hasher threaded through. -/
def nodeRootAtH : Nat → Desc → Value → Nat → Except Err Bytes
  | 0, _, _, _ => .error .proofIncomplete
  | budget + 1, shape, value, index => do
    if index < 1 then throw (.notAGindex index)
    if index == 1 then return (← (hashTreeRootM h shape value).run)
    let layout ← merkleLayout shape value
    let full ← gindexLength index
    let depth := if layout.mixin.isSome then full - 1 else full
    match layout.mixin with
    | some word =>
      if gindexBit index depth then
        if depth != 0 then throw .pathIntoMixin
        return word
    | none => pure ()
    match layout.limit with
    | some capacity => boundedNodeH budget layout index depth 0 capacity
    | none => progressiveNodeH budget layout index depth 0 1
termination_by budget => (budget, 0)

/-- `boundedNode` with the hasher threaded through. -/
def boundedNodeH (budget : Nat) (layout : MerkleLayout)
    (index depth leavesFrom capacity : Nat) : Except Err Bytes := do
  let width := nextPow2 capacity
  let treeDepth := Nat.log2 width
  if depth ≤ treeDepth then
    let span := width >>> depth
    let start := leavesFrom + gindexBelow index depth * span
    let chunks ← (layoutChunksAtM h budget layout start (some (start + span))).run
    (merkleizeBoundedUncheckedM h chunks (some span)).run
  else
    let below := depth - treeDepth
    let leaf := leavesFrom + gindexBelow (index >>> below) treeDepth
    match layout.leaves with
    | .packed _ => throw .pathIntoPacked
    | .nested values =>
      match values[leaf]? with
      | some (some (nestedShape, nestedValue)) =>
        nodeRootAtH budget nestedShape nestedValue (gindexRebase index below)
      | _ => throw .pathIntoGap
termination_by (budget, 1)

/-- `progressiveNode` with the hasher threaded through. -/
def progressiveNodeH (budget : Nat) (layout : MerkleLayout)
    (index depth start capacity : Nat) : Except Err Bytes := do
  let stop ← spineWalk layout.leaves.count index depth start capacity
  if stop.turnedLeft then
    boundedNodeH budget layout index stop.depth stop.leavesFrom stop.capacity
  else
    let rest ← (layoutChunksAtM h budget layout stop.leavesFrom).run
    return (merkleizeProgressiveUncheckedM h rest.toList (Nat.log2 stop.capacity / 2)).run
termination_by (budget, 2)

end

/-- `nodeRoot` under the hasher. -/
def nodeRootH (shape : Desc) (value : Value) (index : Nat) : Except Err Bytes :=
  nodeRootAtH h (shape.nesting + index) shape value index

/-- `buildProof` under the hasher. -/
def buildProofH (shape : Desc) (value : Value) (index : Nat) : Except Err (List Bytes) := do
  (← getBranchIndices index).mapM (nodeRootH h shape value)

/-- `buildMultiproof` under the hasher. -/
def buildMultiproofH (shape : Desc) (value : Value) (indices : List Nat) :
    Except Err (List Bytes) := do
  (← getHelperIndices indices).mapM (nodeRootH h shape value)

/-- `combine` under the hasher. -/
def combineH (left right : Bytes) : Bytes := (combineM (m := Id) h.hash left right).run

/-- `climbBranch` under the hasher. -/
def climbBranchH (index level : Nat) (node : Bytes) (branch : List Bytes) : Bytes :=
  (EthLib.Cryptography.Merkle.climb (m := Id) (fun _ _ => combineH h) level (index >>> level) node branch).run

/-- `calculateMerkleRoot` under the hasher. -/
def calculateMerkleRootH (leaf : Bytes) (proof : List Bytes) (index : Nat) :
    Except Err Bytes := do
  let depth ← gindexLength index
  if proof.length != depth then throw (.branchLength depth proof.length)
  let rebuilt := climbBranchH h index 0 leaf proof
  checkChunk leaf
  checkChunks proof
  return rebuilt

/-- `verifyMerkleProof` under the hasher. -/
def verifyMerkleProofH (leaf : Bytes) (proof : List Bytes) (index : Nat) (root : Bytes) :
    Except Err Bool := do
  let rebuilt ← calculateMerkleRootH h leaf proof index
  return rebuilt == root

/-- `foldLevelNodes` under the hasher. -/
def foldLevelNodesH (depth : Nat) (nodes : List (Nat × Bytes)) :
    List (Nat × Bytes) → Except Err (List (Nat × Bytes) × List (Nat × Bytes))
  | [] => .ok ([], [])
  | (index, node) :: rest => do
    if levelOf index != depth then
      let (parents, kept) ← foldLevelNodesH depth nodes rest
      return (parents, (index, node) :: kept)
    else if index % 2 == 0 then
      match nodeAt nodes (index + 1) with
      | some sibling =>
        let (parents, kept) ← foldLevelNodesH depth nodes rest
        return ((gindexParent index, combineH h node sibling) :: parents, kept)
      | none => throw .proofIncomplete
    else if (nodeAt nodes (index - 1)).isNone then
      throw .proofIncomplete
    else foldLevelNodesH depth nodes rest

/-- `foldLevel` under the hasher. -/
def foldLevelH (depth : Nat) (nodes : List (Nat × Bytes)) :
    Except Err (List (Nat × Bytes)) := do
  let (parents, kept) ← foldLevelNodesH h depth nodes nodes
  return parents ++ kept

/-- `foldToRoot` under the hasher. -/
def foldToRootH : Nat → List (Nat × Bytes) → Except Err Bytes
  | 0, nodes =>
    match nodeAt nodes 1 with
    | some root => .ok root
    | none => .error .proofIncomplete
  | depth + 1, nodes => do foldToRootH depth (← foldLevelH h (depth + 1) nodes)

/-- `calculateMultiMerkleRoot` under the hasher. -/
def calculateMultiMerkleRootH (leaves proof : List Bytes) (indices : List Nat) :
    Except Err Bytes := do
  if leaves.length != indices.length then throw (.leafCount indices.length leaves.length)
  let helpers ← getHelperIndices indices
  if proof.length != helpers.length then throw (.proofLength helpers.length proof.length)
  let nodes := indices.zip leaves ++ helpers.zip proof
  let deepest := (nodes.map fun (index, _) => levelOf index).foldl max 0
  let rebuilt ← foldToRootH h deepest nodes
  checkChunks leaves
  checkChunks proof
  return rebuilt

/-- `verifyMerkleMultiproof` under the hasher. -/
def verifyMerkleMultiproofH (leaves proof : List Bytes) (indices : List Nat) (root : Bytes) :
    Except Err Bool := do
  let rebuilt ← calculateMultiMerkleRootH h leaves proof indices
  return rebuilt == root

end

end SszSpec
