import SszCert.Hasher.Model

/-!
# The hasher with queued reductions (PR 292)

`Model` is the eager hasher: every root is written when its call returns.
This is the hasher after PR 292: a value of 33..128 bytes and the climb and
length mixin of a closed list leave a one-chunk hole and are hashed many at
a time at a flush, and a run handed to a background job takes the queued
entries whose holes lie in it. The state carries the queue, and every
decision that depends on the runners' progress (`enqueue`) is an input.

The pure parts — cells, nodes, layers, the merkleization functions — are
those of `Model`; the state and the operations are restated here, flush by
flush as Go has them, and `Sim` relates the two: with every queued hole
filled, this machine is the eager one, and no hole is read or moved before
its fill.
-/

namespace Ssz.HasherQ

open Ssz.Hasher

variable {C : Type}

/-- A queued reduction (`deferred`): the small value of 33..128 bytes whose
    root is hashed many at a time, or the climb and length mixin of a closed
    list. Like a job, its value is fixed when it is queued (the input is
    copied into the queue), and it left a one-chunk hole at `dst`. `cls` is
    the queue: 0 and 1 the two small widths, 2 the climbs. -/
structure QEntry (C : Type) where
  id : Nat
  dst : Nat
  v : C
  cls : Nat
  deriving Repr

/-- Hasher state. `stack` lists open scopes innermost first; `base` holds
    the chunks outside every scope. -/
structure St (C : Type) where
  base : List (Cell C) := []
  stack : List (Layer C) := []
  /-- In-flight jobs, oldest first (the ring). -/
  jobs : List (Job C) := []
  nextJob : Nat := 0
  /-- `jobMaxEnd`: end of the highest hole since the last full drain. -/
  jobMaxEnd : Nat := 0
  /-- Queued reductions (`deferred`), in the order they were queued. -/
  queue : List (QEntry C) := []
  /-- `queuedEnd`: end of the highest queued hole, 0 when nothing is queued. -/
  queuedEnd : Nat := 0
  /-- The decisions `enqueue` takes that depend on the runners' progress,
      in order: `d` drains the oldest job to make room, `i` reduces the run
      on the walking goroutine, `j` hands it to a job. Supplied with each
      operation by the trace; the proofs hold for every sequence. -/
  choices : List Char := []
  /-- A protocol violation of the model: reading or moving a hole, or a
      state the Go code assumes impossible. The proofs show it stays `none`. -/
  err : Option String := none
  /-- `hashErr`: an error Go records with `setHashErr` (shape mismatch,
      chunk limit) and reports at `HashRoot`. -/
  hashErr : Option String := none
  deriving Repr

/-- The whole buffer: base, then scopes outermost first. -/
def St.cells (s : St C) : List (Cell C) :=
  s.base ++ (s.stack.reverse.map Layer.cells).flatten

/-- Absolute chunk position where the innermost scope's region begins. -/
def St.topStart (s : St C) : Nat :=
  s.base.length + ((s.stack.drop 1).reverse.map (fun l => l.cells.length)).sum

/-- Absolute position where the innermost scope's active region begins
    (after its progressive roots). -/
def St.activeStart (s : St C) : Nat :=
  s.topStart + (match s.stack with | l :: _ => l.prog.length | [] => 0)

def St.fail (s : St C) (msg : String) : St C :=
  match s.err with
  | none => { s with err := some msg }
  | some _ => s

/-- Replace the whole buffer, keeping the region structure. -/
def St.setCells (s : St C) (cs : List (Cell C)) : St C :=
  let nb := s.base.length
  let rec go : List (Layer C) → List (Cell C) → List (Layer C)
    | [], _ => []
    | l :: ls, r => l.setCells (r.take l.cells.length) :: go ls (r.drop l.cells.length)
  { s with base := cs.take nb, stack := (go s.stack.reverse (cs.drop nb)).reverse }

/-- `flushQueued`: every queued entry's value is written into its hole. A
    hole that moved is a protocol violation. -/
def St.flushQueued (s : St C) : St C :=
  let rec go : List (QEntry C) → St C → St C
    | [], s => s
    | q :: qs, s =>
      let (cs, ok) := writeHole q.id q.dst [q.v] s.cells
      let s := s.setCells cs
      go qs (if ok then s else s.fail s!"queued {q.id}: hole at {q.dst} moved before its flush")
  { go s.queue s with queue := [], queuedEnd := 0 }

/-- Flush when a queued hole can lie at or after `pos` (Go compares the
    start of the region it is about to read with `queuedEnd`). -/
def St.flushFrom (s : St C) (pos : Nat) : St C :=
  if pos < s.queuedEnd then s.flushQueued else s

/-- The entries of one queue. -/
def St.qcount (s : St C) (cls : Nat) : Nat := (s.queue.filter (·.cls == cls)).length

/-- Queue an entry whose hole was just left at `dst`, and flush when its
    queue (one of the two small widths, or the climbs) is full: `smallFlush`
    entries synchronously, a run's worth with async hashing (the job then
    takes them). `queuedEnd` is the end of the hole just left. -/
def St.defer (cx : Ctx C) (s : St C) (dst : Nat) (v : C) (cls : Nat) (async : Bool) : St C :=
  let id := s.nextJob
  let s := { s with queue := s.queue ++ [⟨id, dst, v, cls⟩], nextJob := id + 1, queuedEnd := dst + 1 }
  let n := s.qcount cls
  if n ≥ cx.P.smallFlush ∧ (n > cx.P.cap ∨ !async) then s.flushQueued else s

/-- Finish the oldest job: write its results into its hole. -/
def St.drainOldest (s : St C) : St C :=
  match s.jobs with
  | [] => s
  | j :: js =>
    let (cs, ok) := writeHole j.id j.dst j.out s.cells
    let s' := { s.setCells cs with jobs := js }
    if ok then s' else s'.fail s!"job {j.id}: hole at {j.dst} moved before its drain"

/-- `drainJobs`. -/
def St.drainAll (s : St C) : St C :=
  let rec go : Nat → St C → St C
    | 0, s => s
    | n + 1, s => go n s.drainOldest
  let s := s.flushQueued
  { go s.jobs.length s with jobMaxEnd := 0 }

/-- `setHashErr`: the first failure is recorded after everything queued is
    hashed (`firstHashErr`), so a failure among the queued entries stays the
    first; a later one changes nothing. -/
def St.setHashErr (s : St C) (msg : String) : St C :=
  match s.hashErr with
  | none =>
    let s := s.flushQueued
    match s.hashErr with
    | none => { s with hashErr := some msg }
    | some _ => s
  | some _ => s


/-- `drainJobsFor(indx)`: flush the queued holes and drain everything when a
    hole can lie at or after `indx`. -/
def St.drainFor (s : St C) (indx : Nat) : St C :=
  if s.jobs = [] ∧ s.queuedEnd = 0 then s else
  let s := s.flushFrom indx
  -- `jobMaxEnd` is only reset by a full drain, so a region below it drains
  -- (and flushes everything queued) even after the jobs have all finished.
  if indx < s.jobMaxEnd then s.drainAll else s

/-! ## Layer access -/

def St.top? (s : St C) : Option (Layer C) := s.stack.head?

def St.setTop (s : St C) (l : Layer C) : St C :=
  match s.stack with
  | _ :: ls => { s with stack := l :: ls }
  | [] => s

/-- Append a cell at the end of the buffer (the innermost region's tail). -/
def St.push (s : St C) (c : Cell C) : St C :=
  match s.stack with
  | [] => { s with base := s.base ++ [c] }
  | l :: ls =>
    if l.pend = [] then { s with stack := { l with nodes := l.nodes ++ [⟨0, c⟩] } :: ls }
    else { s with stack := { l with tail := l.tail ++ [c] } :: ls }

/-- Read the values of cells, flagging a hole (a read before the drain). -/
def St.vals (s : St C) (cs : List (Cell C)) (what : String) : St C × List C :=
  (if cs.all Cell.isReady then s else s.fail s!"{what}: read a hole", cs.map Cell.val)

/-- Drain the oldest job for every leading `d` decision; the rest of the
    decisions stay for the enqueue that follows. -/
def St.settleWith (s : St C) : List Char → St C
  | 'd' :: rest => s.drainOldest.settleWith rest
  | rest => { s with choices := rest }

/-- `enqueueReduce`: claim a ring slot (draining the oldest when the ring is
    full), snapshot the input (it must hold no hole), and return the holes
    that replace it. The job's results are fixed at enqueue: the worker
    reduces a private copy. -/
def St.enqueue (cx : Ctx C) (s : St C) (input : List (Cell C)) (outChunks dst : Nat) :
    St C × List (Cell C) :=
  let s := s.settleWith s.choices
  match s.choices with
  | 'i' :: rest =>
    -- `reduceInline`: everything queued is hashed first, then the run is
    -- reduced on the walking goroutine and its roots are ready at once.
    let s := { s with choices := rest }
    let s := s.flushQueued
    -- the region is read after the fill, from the buffer
    let input := (s.cells.drop dst).take input.length
    let (s, vs) := s.vals input "inline input"
    (s, (reduceTo cx.H outChunks input.length vs).map Cell.ready)
  | _ =>
  let s := match s.choices with | 'j' :: rest => { s with choices := rest } | _ => s
  -- Without a decision a full ring drains its oldest job (the only way the
  -- old hasher made room).
  let s := if s.jobs.length ≥ cx.P.ring then s.drainOldest else s
  -- The queued entries whose holes lie in the region travel with the job
  -- (`carry`): the job fills them first, so their values are read here.
  let width := input.length
  let carried := s.queue.filter (fun (q : QEntry C) => decide (dst ≤ q.dst ∧ q.dst < dst + width))
  let input : List (Cell C) := input.map (fun (c : Cell C) => match c with
    | .hole v id _ => if carried.any (·.id == id) then Cell.ready v else c
    | c => c)
  -- The holes behind the region move down with the buffer (`shiftQueued`).
  let rest : List (QEntry C) := (s.queue.filter (fun (q : QEntry C) => !decide (dst ≤ q.dst ∧ q.dst < dst + width))).map
    (fun (q : QEntry C) => if q.dst ≥ dst + width then { q with dst := q.dst - (width - outChunks) } else q)
  let s : St C := { s with queue := rest, queuedEnd := rest.foldl (fun (m : Nat) (q : QEntry C) => max m (q.dst + 1)) 0 }
  let (s, vs) := s.vals input "job input"
  let out := reduceTo cx.H outChunks input.length vs
  let id := s.nextJob
  let holes := (List.range outChunks).map (fun k => Cell.hole (out.getD k cx.z0) id k)
  let s := { s with jobs := s.jobs ++ [⟨id, dst, out⟩], nextJob := id + 1,
                    jobMaxEnd := max s.jobMaxEnd (dst + outChunks) }
  (s, holes)

/-! ## Reductions on node lists -/

/-- Hash consecutive pairs of nodes of one depth into nodes one deeper. -/
def St.pairNodes (cx : Ctx C) (s : St C) (ns : List (Node C)) : St C × List (Node C) :=
  let (s, vs) := s.vals (nodeCells ns) "pair"
  (s, (pairUp cx.H vs).map (fun v => ⟨(ns.head?.map (·.depth)).getD 0 + 1, .ready v⟩))

/-- The loop of `collapseAllDepths`: reduce the lowest-depth group (padded
    to even with the zero hash of its depth) until one node remains. Go
    operates on the last `count` cells, the lowest-depth group of a
    deepest-first region. -/
def collapseLoop (cx : Ctx C) (live : Bool) : Nat → St C → List (Node C) → St C × List (Node C)
  | 0, s, ns => (s.fail "collapseAllDepths: no progress", ns)
  | fuel + 1, s, ns =>
    match ns.map (·.depth) |>.min? with
    | none => (s, ns)
    | some low =>
      if (ns.filter (·.depth == low)).length = 1 ∧ ns.all (fun n => n.depth == low || n.depth < low) then (s, ns)
      else
        let cnt := (ns.filter (·.depth == low)).length
        -- Go writes the zero pad at `bufEnd`: a live cell when more of the
        -- region follows the reduced span (progressive group rounds).
        let s := if cnt % 2 = 1 ∧ live then s.fail "collapseAllDepths: zero pad over a live cell" else s
        let ns := if cnt % 2 = 1 then ns ++ [⟨low, .ready (zeroH cx.H cx.z0 low)⟩] else ns
        let cnt := if cnt % 2 = 1 then cnt + 1 else cnt
        let keep := ns.take (ns.length - cnt)
        let grp := ns.drop (ns.length - cnt)
        if grp.all (·.depth == low) then
          let (s, paired) := s.pairNodes cx grp
          collapseLoop cx live fuel s (keep ++ paired)
        else (s.fail "collapseAllDepths: lowest group not at the end", ns)

/-- The end of `collapseAllDepths`: one node remains; expand it to the depth
    `limit` needs (`0` = none). -/
def collapseFinish (cx : Ctx C) (limit : Nat) (live : Bool) (s : St C) : List (Node C) → St C × Cell C
  | [n] =>
    if limit > 0 then
      let s := if n.depth < depthOf limit ∧ live then s.fail "collapseAllDepths: expansion over a live cell" else s
      ((s.vals [n.cell] "expand").1, .ready ((List.range (depthOf limit - n.depth)).foldl
        (fun acc i => cx.H acc (zeroH cx.H cx.z0 (n.depth + i))) n.cell.val))
    else (s, n.cell)
  | _ => (s.fail "collapseAllDepths: did not reduce to one node", .ready cx.z0)

/-- `collapseAllDepths`: reduce a node list to one root, then expand it to the
    depth `limit` needs (`0` = none). -/
def St.collapseAll (cx : Ctx C) (s : St C) (ns : List (Node C)) (limit : Nat)
    (live : Bool := false) : St C × Cell C :=
  collapseFinish cx limit live
    (collapseLoop cx live (2 * ns.length + 64)
      (if limit > 0 ∧ leavesOf ns > limit then s.setHashErr "chunk limit" else s) ns).1
    (collapseLoop cx live (2 * ns.length + 64)
      (if limit > 0 ∧ leavesOf ns > limit then s.setHashErr "chunk limit" else s) ns).2

/-- Treat every node of an uncollapsed scope as depth 0, as Go does when it
    (re)initializes counts from the buffer; a deeper node there is an
    impossible state, flagged. -/
def St.uncollapsedAsLeaves (s : St C) (l : Layer C) : St C × Layer C :=
  if l.collapsed then (s, { l with counted := l.nodes.length })
  else
    let s := if l.nodes.any (·.depth ≠ 0) then s.fail "uncollapsed scope with deep nodes" else s
    (s, { l with nodes := l.nodes.map (fun n => { n with depth := 0 }), counted := l.nodes.length })

/-- Flag a violated expectation. -/
def St.failUnless (s : St C) (ok : Bool) (msg : String) : St C := if ok then s else s.fail msg

/-- One batch round at depth `d`: the whole batches of depth-`d` nodes are
    hashed in place into nodes one deeper. -/
def batchStep (cx : Ctx C) (d : Nat) (s : St C) (ns : List (Node C)) : St C × List (Node C) :=
  (((s.failUnless ((batchGroup cx.P d ns).all (·.depth == d))
      "batch collapse: depth group not where the counts place it").pairNodes cx (batchGroup cx.P d ns)).1,
   ns.take (deeperCount d ns) ++ (s.pairNodes cx (batchGroup cx.P d ns)).2 ++
     (ns.drop (deeperCount d ns)).drop (batchSize cx.P d ns))

/-- Batch rounds from depth `d` up while a depth holds a full batch. -/
def batchLoop (cx : Ctx C) : Nat → Nat → St C → List (Node C) → St C × List (Node C)
  | 0, _, s, ns => (s, ns)
  | fuel + 1, d, s, ns =>
    if (ns.filter (·.depth == d)).length < cx.P.batch then (s, ns)
    else batchLoop cx fuel (d + 1) (batchStep cx d s ns).1 (batchStep cx d s ns).2

/-- The batch rounds of `maybeCollapseBinary` on the innermost scope (after
    its drain): every node becomes counted. -/
def St.collapseBinaryCore (cx : Ctx C) (s : St C) : St C :=
  match s.stack with
  | [] => s
  | l :: _ =>
    (batchLoop cx 64 0 (s.uncollapsedAsLeaves l).1 (s.uncollapsedAsLeaves l).2.nodes).1.setTop
      { (s.uncollapsedAsLeaves l).2 with
        collapsed := true,
        nodes := (batchLoop cx 64 0 (s.uncollapsedAsLeaves l).1 (s.uncollapsedAsLeaves l).2.nodes).2,
        counted := (batchLoop cx 64 0 (s.uncollapsedAsLeaves l).1 (s.uncollapsedAsLeaves l).2.nodes).2.length }

/-- `maybeCollapseBinary` on the innermost scope. -/
def St.collapseBinary (cx : Ctx C) (s : St C) : St C :=
  match s.stack with
  | [] => s
  | l :: _ =>
    if l.pend ≠ [] then s.fail "binary collapse with a pending run"
    else if d0Chunks l < cx.P.batch then s
    else (s.drainFor s.activeStart).collapseBinaryCore cx

/-- Go (re)initializes counts from the buffer when a scope has not collapsed
    yet: the innermost scope with its nodes treated as leaves. -/
def St.normTop (s : St C) : St C :=
  match s.stack with
  | [] => s
  | l :: _ => (s.uncollapsedAsLeaves l).1.setTop (s.uncollapsedAsLeaves l).2

/-- The innermost scope, or `dflt`. -/
def St.topLayer (s : St C) (dflt : Layer C) : Layer C := (s.stack.head?).getD dflt

/-- The job of one cap block of `precollapseCapRun`: the block after the
    first `ncap` nodes, reduced to one node. -/
def St.capJob (cx : Ctx C) (s : St C) (l : Layer C) (ncap : Nat) : St C × List (Cell C) :=
  s.enqueue cx (nodeCells ((l.nodes.drop ncap).take cx.P.cap)) 1 (s.activeStart + ncap)

/-- The rounds of `precollapseCapRun`. Go compacts after every job, so a
    drain triggered by the next enqueue (ring full) finds the earlier holes
    in place. -/
def precollapseLoop (cx : Ctx C) : Nat → St C → Nat → St C
  | 0, s, _ => s
  | fuel + 1, s, ncap =>
    match s.stack with
    | [] => s
    | l :: _ =>
      if (l.nodes.drop ncap).length < cx.P.cap then s
      else precollapseLoop cx fuel
        ((s.capJob cx l ncap).1.setTop (capCompact cx.P ((s.capJob cx l ncap).1.topLayer l) ncap (s.capJob cx l ncap).2))
        (ncap + 1)

/-- `precollapseCapRun`: turn cap-wide spans of the trailing depth-0 run
    into cap-depth nodes reduced in the background. Returns whether jobs
    were emitted. -/
def St.precollapse (cx : Ctx C) (s : St C) : St C × Bool :=
  match s.normTop.stack with
  | [] => (s.normTop, false)
  | l :: _ =>
    if l.nodes.any (fun n => n.depth ≠ 0 ∧ n.depth ≠ cx.P.capDepth) then (s.normTop, false)
    else (precollapseLoop cx ((l.nodes.drop (capCount cx.P l)).length + 1)
            (s.normTop.failUnless ((l.nodes.take (capCount cx.P l)).all (·.depth == cx.P.capDepth) &&
              (l.nodes.drop (capCount cx.P l)).all (·.depth == 0))
              "precollapse: cap nodes not where the counts place them")
            (capCount cx.P l),
          decide ((l.nodes.drop (capCount cx.P l)).length ≥ cx.P.cap) &&
            -- `precollapseCapRun` reports a job only while one is still in
            -- flight: runs the walk reduced itself count as none
            decide ((precollapseLoop cx ((l.nodes.drop (capCount cx.P l)).length + 1)
              (s.normTop.failUnless ((l.nodes.take (capCount cx.P l)).all (·.depth == cx.P.capDepth) &&
                (l.nodes.drop (capCount cx.P l)).all (·.depth == 0))
                "precollapse: cap nodes not where the counts place them")
              (capCount cx.P l)).jobs ≠ []))

/-- Read the deferred elements in order, reducing each to its root. -/
def St.flushFold (cx : Ctx C) : St C → List (List (Cell C)) → St C × List C
  | s, [] => (s, [])
  | s, e :: es =>
    (((s.vals e "flush").1.flushFold cx es).1,
     reduceElem cx.H cx.z0 (s.vals e "flush").2 :: ((s.vals e "flush").1.flushFold cx es).2)

/-- `flushPending` (synchronous): every deferred element becomes one root;
    the raw tail moves down behind them. -/
def St.flushSync (cx : Ctx C) (s : St C) : St C :=
  match s.stack with
  | [] => s
  | l₀ :: _ =>
    if l₀.pend = [] then s else
    -- The run is reduced and what follows it is moved, so the queued holes
    -- in it are filled first; the scope is read again after the fill.
    let s := s.flushQueued
    match s.stack with
    | [] => s
    | l :: _ =>
    (s.flushFold cx l.pend).1.setTop
      { l with nodes := l.nodes ++ (s.flushFold cx l.pend).2.map (fun v => ⟨0, .ready v⟩) ++
                          l.tail.map (fun c => ⟨0, c⟩),
               pend := [], pendC := 0, tail := [] }

/-- One binary round: `cap / c` elements reduced in the background to one
    root, written where the run begins. -/
def St.binRound (cx : Ctx C) (c : Nat) (s : St C) (l : Layer C) : St C :=
  (s.enqueue cx (l.pend.take (cx.P.cap / c)).flatten 1 (s.activeStart + (nodeCells l.nodes).length)).1.setTop
    (binRoundLayer cx.P c
      ((s.enqueue cx (l.pend.take (cx.P.cap / c)).flatten 1 (s.activeStart + (nodeCells l.nodes).length)).1.topLayer l)
      (s.enqueue cx (l.pend.take (cx.P.cap / c)).flatten 1 (s.activeStart + (nodeCells l.nodes).length)).2)

def St.progRound (cx : Ctx C) (c : Nat) (s : St C) (l : Layer C) : St C :=
  (s.enqueue cx (l.pend.take (cx.P.cap / c)).flatten (cx.P.cap / c) (s.activeStart + (nodeCells l.nodes).length)).1.setTop
    (progRoundLayer (cx.P.cap / c)
      ((s.enqueue cx (l.pend.take (cx.P.cap / c)).flatten (cx.P.cap / c) (s.activeStart + (nodeCells l.nodes).length)).1.topLayer l)
      (s.enqueue cx (l.pend.take (cx.P.cap / c)).flatten (cx.P.cap / c) (s.activeStart + (nodeCells l.nodes).length)).2)

/-- The rounds of `flushPendingAsync` (`dflt`: the scope it started on). -/
def flushAsyncLoop (cx : Ctx C) (dflt : Layer C) (c : Nat) : Nat → St C → Bool → St C × Bool
  | 0, s, e => (s, e)
  | fuel + 1, s, e =>
    if (s.topLayer dflt).pend.length < cx.P.cap / c then (s, e)
    else if (s.topLayer dflt).progressive then
      flushAsyncLoop cx dflt c fuel (s.progRound cx c (s.topLayer dflt)) true
    else if !asyncRootCompatible (s.topLayer dflt) (Nat.log2 (cx.P.cap / c)) then (s, e)
    else flushAsyncLoop cx dflt c fuel (s.binRound cx c (s.topLayer dflt)) true

/-- `flushPendingAsync`: cap-wide prefixes of the deferred run become
    background jobs. Returns whether any job was emitted. -/
def St.flushAsync (cx : Ctx C) (s : St C) : St C × Bool :=
  match s.stack with
  | [] => (s, false)
  | l :: _ =>
    ((flushAsyncLoop cx l l.pendC (l.pend.length + 1) s false).1.setTop
      (flushFinish ((flushAsyncLoop cx l l.pendC (l.pend.length + 1) s false).1.topLayer l)),
     (flushAsyncLoop cx l l.pendC (l.pend.length + 1) s false).2)

/-- `flushPending(layer, allowAsync)` on the innermost scope. -/
def St.flush (cx : Ctx C) (s : St C) (allowAsync async : Bool) : St C :=
  match s.stack with
  | [] => s
  | l :: _ =>
    let c := l.pendC
    if allowAsync ∧ l.pend ≠ [] ∧ c > 0 ∧ c ≤ cx.P.cap ∧ c &&& (c - 1) = 0 ∧ async then
      let (s', emitted) := s.flushAsync cx
      if emitted then s' else s.flushSync cx
    else s.flushSync cx

/-- The root of a progressive group: a background job when the group is a
    plain run of leaves of a size the async path takes, else reduced here. -/
def St.groupRoot (cx : Ctx C) (async : Bool) (s : St C) (l : Layer C) (k : Nat) : St C × Cell C :=
  if async ∧ (l.nodes.take k).all (·.depth == 0) ∧ leavesOf (l.nodes.take k) = 4 ^ l.level ∧
      4 ^ l.level ≥ cx.P.asyncMin ∧ 4 ^ l.level ≤ cx.P.cap then
    ((s.enqueue cx (nodeCells (l.nodes.take k)) 1 (s.topStart + l.prog.length)).1,
     ((s.enqueue cx (nodeCells (l.nodes.take k)) 1 (s.topStart + l.prog.length)).2.head?.getD (.ready cx.z0)))
  else (s.flushFrom (s.topStart + l.prog.length)).collapseAll cx (l.nodes.take k) (4 ^ l.level) (decide (l.nodes.length > k))

/-- The rounds of `maybeCollapseProgressive`: every complete group becomes a
    progressive root. Go updates the scope in place, so a round re-reads it
    after its enqueue (a ring-full drain may have readied cells). -/
def progRounds (cx : Ctx C) (async : Bool) : Nat → St C → Layer C → Bool → St C × Layer C × Bool
  | 0, s, l, f => (s, l, f)
  | fuel + 1, s, l, f =>
    if leavesOf (l.nodes.take l.counted) < 4 ^ l.level then (s, l, f) else
    if consumeCount (l.nodes.take l.counted) (4 ^ l.level) = 0 then (s, l, f) else
    progRounds cx async fuel
      ((s.groupRoot cx async l (consumeCount (l.nodes.take l.counted) (4 ^ l.level))).1.setTop
        (roundLayer ((s.groupRoot cx async l (consumeCount (l.nodes.take l.counted) (4 ^ l.level))).1.topLayer l)
          (consumeCount (l.nodes.take l.counted) (4 ^ l.level))
          (s.groupRoot cx async l (consumeCount (l.nodes.take l.counted) (4 ^ l.level))).2))
      (roundLayer ((s.groupRoot cx async l (consumeCount (l.nodes.take l.counted) (4 ^ l.level))).1.topLayer l)
          (consumeCount (l.nodes.take l.counted) (4 ^ l.level))
          (s.groupRoot cx async l (consumeCount (l.nodes.take l.counted) (4 ^ l.level))).2)
      true

/-- Step 2 of a synchronous progressive collapse: pair the nodes depth by
    depth, deepest first (the odd one kept). -/
def progCompact (cx : Ctx C) : Nat → St C → List (Node C) → St C × List (Node C)
  | 0, s, _ => (s, [])
  | fuel + 1, s, ns =>
    ((progCompact cx fuel (s.pairNodes cx ((ns.filter (·.depth == fuel)).take
        (2 * ((ns.filter (·.depth == fuel)).length / 2)))).1 ns).1,
     (s.pairNodes cx ((ns.filter (·.depth == fuel)).take (2 * ((ns.filter (·.depth == fuel)).length / 2)))).2 ++
       (ns.filter (·.depth == fuel)).drop (2 * ((ns.filter (·.depth == fuel)).length / 2)) ++
       (progCompact cx fuel (s.pairNodes cx ((ns.filter (·.depth == fuel)).take
        (2 * ((ns.filter (·.depth == fuel)).length / 2)))).1 ns).2)

/-- After the rounds. -/
def progFinish (cx : Ctx C) (async : Bool) (r : St C × Layer C × Bool) : St C :=
  if !r.2.2 then (if !async then r.1.collapseBinary cx else r.1)
  else if async then r.1.setTop { r.2.1 with collapsed := true }
  else
    ((progCompact cx (maxDepthOf r.2.1.nodes + 1) r.1 r.2.1.nodes).1.setTop
      { r.2.1 with nodes := (progCompact cx (maxDepthOf r.2.1.nodes + 1) r.1 r.2.1.nodes).2,
                   counted := (progCompact cx (maxDepthOf r.2.1.nodes + 1) r.1 r.2.1.nodes).2.length,
                   collapsed := true }).collapseBinary cx

/-- (Re)initialize a progressive scope's counts. -/
def St.progInit (s : St C) (l : Layer C) : St C :=
  ((if !l.collapsed ∧ (l.prog ≠ [] ∨ l.level ≠ 0) then s.fail "uncollapsed progressive scope with roots" else s).uncollapsedAsLeaves l).1.setTop
    ((if !l.collapsed ∧ (l.prog ≠ [] ∨ l.level ≠ 0) then s.fail "uncollapsed progressive scope with roots" else s).uncollapsedAsLeaves l).2

/-- The rounds and their finish, on the (re)initialized scope. -/
def St.progCore (cx : Ctx C) (async : Bool) (s : St C) : St C :=
  match s.stack with
  | [] => s
  | l :: _ => progFinish cx async (progRounds cx async (l.nodes.length + 1) s l false)

/-- `maybeCollapseProgressive` on the innermost scope. -/
def St.collapseProgressive (cx : Ctx C) (s : St C) (async : Bool) : St C :=
  match (s.drainFor s.topStart).stack with
  | [] => s.drainFor s.topStart
  | l :: _ =>
    if async ∧ l.level ≥ cx.P.precollapseLevel then
      (if (((s.drainFor s.topStart).progInit l).precollapse cx).2 then
        (((s.drainFor s.topStart).progInit l).precollapse cx).1
       else (((s.drainFor s.topStart).progInit l).precollapse cx).1.progCore cx async)
    else ((s.drainFor s.topStart).progInit l).progCore cx async

/-- The partial last group's root joins the roots. -/
def St.closePartial (cx : Ctx C) (s : St C) (l : Layer C) : St C × Layer C :=
  if l.nodes ≠ [] then
    ((s.collapseAll cx l.nodes (4 ^ l.level)).1,
     { l with prog := l.prog ++ [(s.collapseAll cx l.nodes (4 ^ l.level)).2], nodes := [], counted := 0 })
  else (s, l)

/-- The fold of the roots, right to left. -/
def St.closeFold (cx : Ctx C) (s : St C) : St C × Cell C :=
  match s.stack with
  | [] => (s, .ready cx.z0)
  | l :: _ => ((s.vals l.prog "fold").1, .ready ((s.vals l.prog "fold").2.foldr (fun r acc => cx.H r acc) cx.z0))

/-- After the collapses and the drain. -/
def St.closeTail (cx : Ctx C) (s : St C) : St C × Cell C :=
  match s.stack with
  | [] => (s, .ready cx.z0)
  | l :: _ => (((s.closePartial cx l).1.setTop (s.closePartial cx l).2).drainAll).closeFold cx

/-- `collapseProgressiveLayer`: finalize all groups, the partial remainder,
    and fold the roots right to left. Returns the root cell. -/
def St.closeProgressive (cx : Ctx C) (s : St C) (async : Bool) : St C × Cell C :=
  (if (s.collapseProgressive cx async).jobs ≠ [] then
      ((s.collapseProgressive cx async).drainAll).collapseProgressive cx async
    else s.collapseProgressive cx async).drainAll.closeTail cx

/-- Hasher API calls, as the engines make them. Every call carries whether
    async hashing is in effect (`asyncShared()` is read per call). -/
inductive Op (C : Type) where
  | startTree (t : TreeType) (packed : Bool)
  | index
  | leaf (v : C)
  /-- `PutBytes` of 33..128 bytes: `v` is the root of the padded value; `wide`
      for 65..128 bytes (the second queue). -/
  | leafSmall (v : C) (wide async : Bool)
  | collapse (async : Bool)
  | merkleize (async : Bool)
  | merkleizeMixin (num limit : Nat) (async : Bool)
  | merkleizeProg (async : Bool)
  | merkleizeProgMixin (num : Nat) (async : Bool)
  | merkleizeProgActive (af : C) (async : Bool)
  deriving Repr

/-- Pop the innermost scope and append its root to the enclosing region. -/
def St.popWith (s : St C) (root : Cell C) : St C :=
  match s.stack with
  | [] => s
  | _ :: ls => ({ s with stack := ls } : St C).push root

/-- Record a chunk-limit overflow. -/
def St.setHashErrIf (s : St C) (b : Bool) : St C := if b then s.setHashErr "chunk limit" else s

/-- The binary root of a scope with a chunk limit (`0` = as many as there
    are): a collapsed scope reduces through `collapseAllDepths`, any other
    through `merkleizeImpl`. -/
def St.binRoot (cx : Ctx C) (s : St C) (l : Layer C) (limit : Nat) : St C × Cell C :=
  if l.collapsed then (s.flushFrom s.activeStart).collapseAll cx l.nodes limit
  else (((s.vals l.cells "merkleize").1.setHashErrIf (merkleizeImpl cx.H cx.z0 (l.cells.map Cell.val) limit).2),
        .ready (merkleizeImpl cx.H cx.z0 (l.cells.map Cell.val) limit).1)

/-- The non-deferred close of `Merkleize`: flush, drain, root, pop. -/
def St.closeBinary (cx : Ctx C) (s : St C) (limit : Nat) (_async : Bool) : St C :=
  match ((s.flushSync cx).drainFor (s.flushSync cx).topStart).stack with
  | [] => (s.flushSync cx).drainFor (s.flushSync cx).topStart
  | l :: _ =>
    (((s.flushSync cx).drainFor (s.flushSync cx).topStart).binRoot cx l limit).1.popWith
      (((s.flushSync cx).drainFor (s.flushSync cx).topStart).binRoot cx l limit).2

/-- The close of `MerkleizeWithMixin` after its flush and drain: root, mix in
    the length, pop. -/
def St.mixinClose (cx : Ctx C) (s : St C) (num limit : Nat) (async : Bool) : St C :=
  match s.stack with
  | [] => s
  | l :: _ =>
    -- The climb to the limit's depth and the length mixin are queued
    -- (`deferClimb`); the scope's root chunk becomes the hole.
    let (s, root) := s.binRoot cx l limit
    let (s, rv) := s.vals [root] "mixin"
    let v := cx.H (rv.head?.getD cx.z0) (cx.word num)
    let dst := s.topStart
    let s := s.popWith (.hole v s.nextJob 0)
    s.defer cx dst v 2 async

/-- `MerkleizeProgressiveWithMixin` / `WithActiveFields`. -/
def St.closeProgWord (cx : Ctx C) (s : St C) (w : C) (async : Bool) (queued : Bool := false) : St C :=
  match s.stack with
  | [] => s.fail "merkleize without a scope"
  | l :: _ =>
    let s := if !l.progressive ∧ l.incremental then s.setHashErr "scope shape mismatch" else s
    let s := if l.pend ≠ [] then s.flushSync cx else s
    let s := s.drainFor s.topStart
    match s.stack with
    | [] => s
    | l :: _ =>
      let (s, root) :=
        if l.progressive ∧ l.prog ≠ [] then s.closeProgressive cx async
        else
          let (s, vs) := s.vals l.cells "merkleize"
          (s, .ready (progImpl cx.H cx.z0 (vs.length + 1) 0 vs))
      let (s, rv) := s.vals [root] "mixin"
      let v := cx.H (rv.head?.getD cx.z0) w
      if queued then
        let dst := s.topStart
        (s.popWith (.hole v s.nextJob 0)).defer cx dst v 2 async
      else s.popWith (.ready v)

def St.step (cx : Ctx C) (s : St C) : Op C → St C
  | .startTree t packed =>
    let s := match s.stack with
      | l :: _ => if t ≠ TreeType.none ∧ l.pend ≠ [] then s.flushSync cx else s
      | [] => s
    { s with stack := { incremental := t ≠ TreeType.none, legacy := false, progressive := t == TreeType.progressive,
                        packed := packed } :: s.stack }
  | .index =>
    { s with stack := { incremental := false, legacy := true, progressive := false, packed := false } :: s.stack }
  | .leaf v => s.push (.ready v)
  | .leafSmall v wide async =>
    let dst := s.cells.length
    (s.push (.hole v s.nextJob 0)).defer cx dst v (if wide then 1 else 0) async
  | .collapse async =>
    match s.stack with
    | [] => s
    | l :: _ =>
      if !l.incremental then s else
      if l.pend ≠ [] ∧ async ∧ l.pend.length * l.pendC < cx.P.cap then s else
      let s := if l.pend ≠ [] then s.flush cx async async else s
      match s.stack with
      | [] => s
      | l :: _ =>
      if l.progressive then
        if async ∧ l.cells.length - l.prog.length < cx.P.active then s else
        let s := if l.pend ≠ [] then s.flushSync cx else s
        s.collapseProgressive cx async
      else
        if l.pend ≠ [] then s else
        if async then (s.precollapse cx).1 else s.collapseBinary cx
  | .merkleize async =>
    match s.stack with
    | [] => s.fail "merkleize without a scope"
    | l :: ls =>
      let s := if l.progressive then s.setHashErr "scope shape mismatch" else s
      let deferrable := !l.legacy && (!l.incremental || (!l.progressive && !l.collapsed && l.pend = []))
      let width := deferrableWidth cx.P (l.cells.length)
      match deferrable, ls, width with
      | true, p :: _, some c =>
        if !p.incremental then s.closeBinary cx 0 async else
        -- A run that does not extend contiguously or has another width is
        -- flushed before the child joins it: Go's flushPending fills every
        -- queued hole first, the child's region included (it still sits at
        -- the end of the buffer), so the holes are filled here, with the
        -- child still open, before its region becomes the run's element.
        let s := if p.pend ≠ [] ∧ (p.pendC ≠ c ∨ p.tail ≠ []) then s.flushQueued else s
        let l := s.topLayer l
        let ls := s.stack.drop 1
        let elem := l.cells ++ List.replicate (c - l.cells.length) (.ready cx.z0)
        let s := ({ s with stack := ls } : St C)
        -- a run that does not extend contiguously or has another width flushes first
        let s := match s.stack with
          | p :: _ => if p.pend ≠ [] ∧ (p.pendC ≠ c ∨ p.tail ≠ []) then s.flushSync cx else s
          | [] => s
        match s.stack with
        | p :: _ =>
          let s := s.setTop { p with pendC := c, pend := p.pend ++ [elem] }
          if (p.pend.length + 1) * c ≥ cx.P.cap then s.flush cx true async else s
        | [] => s
      | _, _, _ => s.closeBinary cx 0 async
  | .merkleizeMixin num limit async =>
    match s.stack with
    | [] => s.fail "merkleize without a scope"
    | l :: _ =>
      (((if l.progressive then s.setHashErr "scope shape mismatch" else s).flushSync cx).drainFor
        ((if l.progressive then s.setHashErr "scope shape mismatch" else s).flushSync cx).topStart).mixinClose cx num limit async
  | .merkleizeProg async =>
    match s.stack with
    | [] => s.fail "merkleize without a scope"
    | l :: _ =>
      let s := if !l.progressive ∧ l.incremental then s.setHashErr "scope shape mismatch" else s
      let s := if l.pend ≠ [] then s.flushSync cx else s
      let s := s.drainFor s.topStart
      match s.stack with
      | [] => s
      | l :: _ =>
        if l.progressive then
          let (s, root) := s.closeProgressive cx async
          s.popWith root
        else
          let (s, vs) := s.vals l.cells "merkleize"
          s.popWith (.ready (progImpl cx.H cx.z0 (vs.length + 1) 0 vs))
  | .merkleizeProgMixin num async => s.closeProgWord cx (cx.word num) async true
  | .merkleizeProgActive af async => s.closeProgWord cx af async

/-- Run a sequence of operations from the empty hasher. -/
def run (cx : Ctx C) (ops : List (Op C)) : St C :=
  ops.foldl (St.step cx) {}

/-- `HashRoot`: drain, then the single remaining chunk. -/
def St.root (s : St C) : Option C :=
  let s := s.drainAll
  if s.err.isSome ∨ s.hashErr.isSome ∨ s.stack ≠ [] then none
  else match readyVals s.base with
    | some [v] => some v
    | _ => none


end Ssz.HasherQ
