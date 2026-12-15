import SszCert.Hasher.ModelQ
import SszCert.Hasher.Tree
import SszCert.Hasher.State

/-!
# The queued hasher against the eager one

`ModelQ` is the hasher after PR 292; `Model` is the eager hasher that
`run_stree` proves correct. This file relates them: a lazy state whose queued
holes are filled with the values they carry is an eager state (`toEager`),
and the claim is that for every tree of calls the lazy machine's filled view
follows the eager machine's view step by step and that no queued hole is
read or moved before its flush (`err` stays `none`). The root is then the
specified root by `run_stree`.

What is proved here so far is marked; the per-operation commutation and the
flush-discipline obligations that remain are stated as `sorry` and listed
in `audit-axioms.sh`'s report, so the status is explicit.
-/

namespace Ssz.HasherQ

open Ssz.Hasher

variable {C : Type}

/-! ## Operations and trees -/

/-- The eager operation a lazy one stands for: a small put is a leaf. -/
def Op.erase : Op C → Hasher.Op C
  | .startTree t p => .startTree t p
  | .index => .index
  | .leaf v => .leaf v
  | .leafSmall v _ _ => .leaf v
  | .collapse a => .collapse a
  | .merkleize a => .merkleize a
  | .merkleizeMixin n l a => .merkleizeMixin n l a
  | .merkleizeProg a => .merkleizeProg a
  | .merkleizeProgMixin n a => .merkleizeProgMixin n a
  | .merkleizeProgActive af a => .merkleizeProgActive af a

/-- The lazy operation of an eager one (no small puts). -/
def Op.ofEager : Hasher.Op C → Op C
  | .startTree t p => .startTree t p
  | .index => .index
  | .leaf v => .leaf v
  | .collapse a => .collapse a
  | .merkleize a => .merkleize a
  | .merkleizeMixin n l a => .merkleizeMixin n l a
  | .merkleizeProg a => .merkleizeProg a
  | .merkleizeProgMixin n a => .merkleizeProgMixin n a
  | .merkleizeProgActive af a => .merkleizeProgActive af a

theorem Op.erase_ofEager (op : Hasher.Op C) : (Op.ofEager op).erase = op := by
  cases op <;> rfl

mutual
/-- A scope of any kind, with leaves that may be small puts. -/
inductive QTree (C : Type) where
  | mk (kind : SKind) (packed : Bool) (body : QBody C) (close : CloseOp C)
/-- A body: leaves, small puts (33..128 bytes, queued), hints, children. -/
inductive QBody (C : Type) where
  | nil
  | leaf (v : C) (rest : QBody C)
  | small (v : C) (wide async : Bool) (rest : QBody C)
  | collapse (async : Bool) (rest : QBody C)
  | sub (t : QTree C) (rest : QBody C)
end

mutual
/-- The eager tree: every small put is a leaf of its root. -/
def QTree.erase : QTree C → STree C
  | .mk k p b c => .mk k p b.erase c
def QBody.erase : QBody C → SBody C
  | .nil => .nil
  | .leaf v r => .leaf v r.erase
  | .small v _ _ r => .leaf v r.erase
  | .collapse a r => .collapse a r.erase
  | .sub t r => .sub t.erase r.erase
end

mutual
def QTree.ops : QTree C → List (Op C)
  | .mk k p b c => Op.ofEager (k.openOp p) :: b.ops ++ [Op.ofEager c.op]
def QBody.ops : QBody C → List (Op C)
  | .nil => []
  | .leaf v r => .leaf v :: r.ops
  | .small v w a r => .leafSmall v w a :: r.ops
  | .collapse a r => .collapse a :: r.ops
  | .sub t r => t.ops ++ r.ops
end

mutual
theorem QTree.ops_erase (t : QTree C) : t.ops.map Op.erase = t.erase.ops := by
  cases t with
  | mk k p b c =>
    simp only [QTree.ops, QTree.erase, STree.ops, List.map_cons, List.map_append, List.map_cons, List.map_nil,
      Op.erase_ofEager, QBody.ops_erase]
theorem QBody.ops_erase (b : QBody C) : b.ops.map Op.erase = b.erase.ops := by
  cases b with
  | nil => rfl
  | leaf v r => simp only [QBody.ops, QBody.erase, SBody.ops, List.map_cons, Op.erase, QBody.ops_erase]
  | small v w a r => simp only [QBody.ops, QBody.erase, SBody.ops, List.map_cons, Op.erase, QBody.ops_erase]
  | collapse a r => simp only [QBody.ops, QBody.erase, SBody.ops, List.map_cons, Op.erase, QBody.ops_erase]
  | sub t r => simp only [QBody.ops, QBody.erase, SBody.ops, List.map_append, QTree.ops_erase, QBody.ops_erase]
end

/-! ## The eager view of a lazy state -/

/-- The queued holes filled with the values they carry. -/
def fillQueued (q : List (QEntry C)) : List (Cell C) → List (Cell C)
  | [] => []
  | .hole v id i :: cs => (if q.any (·.id == id) then .ready v else .hole v id i) :: fillQueued q cs
  | c :: cs => c :: fillQueued q cs

theorem fillQueued_length (q : List (QEntry C)) (cs : List (Cell C)) : (fillQueued q cs).length = cs.length := by
  induction cs with
  | nil => rfl
  | cons c cs ih => cases c <;> simp [fillQueued, ih]

/-- The eager state a lazy one stands for: queue and decisions dropped,
    queued holes filled. -/
def St.toEager (s : St C) : Hasher.St C :=
  ({ base := s.base, stack := s.stack, jobs := s.jobs, nextJob := s.nextJob, jobMaxEnd := s.jobMaxEnd,
     err := s.err, hashErr := s.hashErr } : Hasher.St C).setCells (fillQueued s.queue s.cells)

/-- The queue discipline a lazy state keeps: no decisions pending, every
    queued entry's hole in place, ids distinct from each other and from the
    jobs', holes below `queuedEnd`, the queue in buffer order. -/
structure QueueOK (s : St C) : Prop where
  choices : s.choices = []
  holes : ∀ q ∈ s.queue, s.cells[q.dst]? = some (.hole q.v q.id 0)
  nodup : (s.queue.map (·.id)).Nodup
  disjoint : ∀ q ∈ s.queue, ∀ j ∈ s.jobs, q.id ≠ j.id
  bound : ∀ q ∈ s.queue, q.dst < s.queuedEnd
  empty : s.queue = [] → s.queuedEnd = 0
  ordered : s.queue.Pairwise (fun a b => a.dst < b.dst)
  qids : ∀ q ∈ s.queue, q.id < s.nextJob

/-- The empty hasher. -/
theorem queueOK_empty : QueueOK ({} : St C) := by
  refine ⟨rfl, ?_, List.nodup_nil, ?_, ?_, fun _ => rfl, List.Pairwise.nil, ?_⟩ <;> intros <;> simp_all

theorem toEager_empty : ({} : St C).toEager = ({} : Hasher.St C) := rfl

/-! ## The simulation

Per operation: from a lazy state keeping the queue discipline, whose eager
view satisfies the eager invariant, the step keeps the discipline, reads
no unfilled hole, and its eager view is the eager step of the view. The
proof goes operation by operation through the flush points `ModelQ`
mirrors from Go; each case is an obligation listed below. -/

/-! ## Flushing the queue keeps the eager view

`St.setCells` of the lazy state is the eager one's, so its shape lemma
transfers; writing a queued value into its hole (in place by `QueueOK`)
keeps every value; so the flush keeps the erased view and the errors. -/

theorem setCells_go_eq (ls : List (Layer C)) (r : List (Cell C)) :
    St.setCells.go ls r = Hasher.St.setCells.go ls r := by
  induction ls generalizing r with
  | nil => rfl
  | cons l ls ih => simp only [St.setCells.go, Hasher.St.setCells.go, ih]

theorem St.cells_length (s : St C) :
    s.cells.length = s.base.length + (s.stack.reverse.map (fun l => l.cells.length)).sum := by
  simp only [St.cells, List.length_append, List.length_flatten, List.map_map]
  rfl

theorem St.setCells_spec (s : St C) (cs : List (Cell C)) (h : cs.length = s.cells.length) :
    (s.setCells cs).base.length = s.base.length ∧
    Layer.SameShapes s.stack (s.setCells cs).stack ∧
    (s.setCells cs).cells = cs := by
  have hl := St.cells_length s
  have hr : (cs.drop s.base.length).length = (s.stack.reverse.map (fun l => l.cells.length)).sum := by
    rw [List.length_drop, h, hl]; omega
  obtain ⟨hs, hc⟩ := setCells_go_spec s.stack.reverse _ hr
  unfold St.setCells
  simp only [setCells_go_eq]
  refine ⟨by rw [List.length_take, h, hl]; omega, ?_, ?_⟩
  · have := SameShapes_reverse hs
    simpa using this
  · simp only [St.cells, List.reverse_reverse, hc, List.take_append_drop]

@[simp] theorem St.setCells_err (s : St C) (cs : List (Cell C)) : (s.setCells cs).err = s.err := rfl
@[simp] theorem St.setCells_hashErr (s : St C) (cs : List (Cell C)) : (s.setCells cs).hashErr = s.hashErr := rfl

/-- The erased view of a lazy state's own buffer (holes and all). -/
def St.view (s : St C) : List (Cell C) × List (Layer C) := (s.base.map Cell.erase, s.stack.map Layer.erase)

theorem viewQ_setCells (s : St C) (cs : List (Cell C)) (hl : cs.length = s.cells.length)
    (hv : cs.map Cell.val = s.cells.map Cell.val) : (s.setCells cs).view = s.view := by
  obtain ⟨hb, hs, hc⟩ := St.setCells_spec s cs hl
  rw [← hc] at hv
  unfold St.cells at hv
  obtain ⟨h1, h2⟩ := map_append_split hb hv
  have hsr := SameShapes_reverse hs
  have := layers_erase_eq hsr h2
  unfold St.view
  rw [erase_eq_of_vals h1]
  congr 1
  have e1 := congrArg List.reverse this
  simpa [List.map_reverse] using e1

theorem fillQueued_vals (q : List (QEntry C)) (cs : List (Cell C)) :
    (fillQueued q cs).map Cell.val = cs.map Cell.val := by
  induction cs with
  | nil => rfl
  | cons c cs ih => cases c with
    | ready v => simp [fillQueued, ih]
    | hole v id i =>
      simp only [fillQueued, List.map_cons, ih]
      congr 1
      split <;> rfl

/-- The eager view of a lazy state is its own erased view: filling holes
    changes no value. -/
theorem toEager_view (s : St C) : s.toEager.view = s.view := by
  unfold St.toEager
  have hl : (fillQueued s.queue s.cells).length = s.cells.length := fillQueued_length _ _
  exact view_setCells _ _ hl (fillQueued_vals _ _)

/-- Writing the queued entries' values into their holes, all in place and
    with distinct ids, keeps the erased view and the errors. -/
theorem flushQueued_go_spec (qs : List (QEntry C)) : ∀ (s : St C),
    (∀ q ∈ qs, s.cells[q.dst]? = some (.hole q.v q.id 0)) → (qs.map (·.id)).Nodup →
    (St.flushQueued.go qs s).view = s.view ∧ (St.flushQueued.go qs s).err = s.err ∧
    (St.flushQueued.go qs s).hashErr = s.hashErr ∧ (St.flushQueued.go qs s).choices = s.choices ∧
    (St.flushQueued.go qs s).jobs = s.jobs ∧ (St.flushQueued.go qs s).nextJob = s.nextJob := by
  induction qs with
  | nil => intro s _ _; exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  | cons q qs ih =>
    intro s hh hn
    have hq0 := hh q (List.mem_cons_self)
    have h0 : HoleAt q.id q.dst [q.v] s.cells := by
      intro k hk
      have hk0 : k = 0 := by simp at hk; omega
      subst hk0
      exact ⟨0, by simpa using hq0⟩
    have hw := writeHole_spec q.id q.dst [q.v] s.cells h0
    have hl : (fillAt q.dst [q.v] s.cells).length = s.cells.length := fillAt_length _ _ _
    have hv : (fillAt q.dst [q.v] s.cells).map Cell.val = s.cells.map Cell.val := fillAt_vals _ _ _
    obtain ⟨_, _, hc⟩ := St.setCells_spec s _ hl
    have hview := viewQ_setCells s _ hl hv
    have hnot := (List.nodup_cons.mp hn).1
    have hh' : ∀ q' ∈ qs, (s.setCells (fillAt q.dst [q.v] s.cells)).cells[q'.dst]? =
        some (.hole q'.v q'.id 0) := by
      intro q' hq'
      have hq's := hh q' (List.mem_cons_of_mem _ hq')
      have hne : q'.dst ≠ q.dst := by
        intro heq
        rw [heq, hq0] at hq's
        simp only [Option.some.injEq, Cell.hole.injEq] at hq's
        exact hnot (List.mem_map.mpr ⟨q', hq', by simpa using hq's.2.1.symm⟩)
      rw [hc, fillAt_getElem?, hq's]
      simp only [Option.map_some, List.length_cons, List.length_nil]
      rw [if_neg (by omega)]
    obtain ⟨h1, h2, h3, h4, h5, h6⟩ := ih _ hh' (List.nodup_cons.mp hn).2
    simp only [St.flushQueued.go, hw]
    exact ⟨h1.trans hview, h2.trans (St.setCells_err _ _), h3.trans (St.setCells_hashErr _ _), h4, h5, h6⟩

/-- **The flush of the queue is the identity on the eager view** and keeps
    both errors: the per-operation flush points of `ModelQ` can be erased. -/
theorem toEager_flushQueued (s : St C) (hq : QueueOK s) :
    s.flushQueued.toEager.view = s.toEager.view ∧ s.flushQueued.err = s.err ∧
    s.flushQueued.hashErr = s.hashErr := by
  obtain ⟨h1, h2, h3, _⟩ := flushQueued_go_spec s.queue s hq.holes hq.nodup
  rw [toEager_view, toEager_view]
  exact ⟨h1, h2, h3⟩

/-- After the flush the queue is empty and the discipline holds trivially. -/
theorem queueOK_flushQueued (s : St C) (hq : QueueOK s) : QueueOK s.flushQueued := by
  obtain ⟨_, _, _, h4, h5, _⟩ := flushQueued_go_spec s.queue s hq.holes hq.nodup
  refine ⟨h4.trans hq.choices, ?_, List.nodup_nil, ?_, ?_, fun _ => rfl, List.Pairwise.nil, ?_⟩ <;>
    intros <;> simp_all [St.flushQueued]

/-! ## The per-operation cases

Each operation is one obligation; `step_sim` assembles them. A view is
erased base and stack; `viewPush` is what both machines' `push` does to it. -/

def viewPush (v : List (Cell C) × List (Layer C)) (c : Cell C) : List (Cell C) × List (Layer C) :=
  match v.2 with
  | [] => (v.1 ++ [c.erase], [])
  | l :: ls => (v.1, (if l.pend = [] then { l with nodes := l.nodes ++ [⟨0, c.erase⟩] }
      else { l with tail := l.tail ++ [c.erase] }) :: ls)

theorem eager_push_view (t : Hasher.St C) (c : Cell C) : (t.push c).view = viewPush t.view c := by
  cases h : t.stack with
  | nil => simp [Hasher.St.push, Hasher.St.view, viewPush, h]
  | cons l ls =>
    by_cases hp : l.pend = [] <;> simp [Hasher.St.push, Hasher.St.view, viewPush, h, hp, Layer.erase, Node.erase]

theorem lazy_push_view (s : St C) (c : Cell C) : (s.push c).view = viewPush s.view c := by
  cases h : s.stack with
  | nil => simp [St.push, St.view, viewPush, h]
  | cons l ls =>
    by_cases hp : l.pend = [] <;> simp [St.push, St.view, viewPush, h, hp, Layer.erase, Node.erase]

/-- `index` opens a legacy scope on both machines; nothing is read. -/
theorem step_sim_index (cx : Ctx C) (s : St C) (hq : QueueOK s) :
    QueueOK (s.step cx .index) ∧ (s.step cx .index).err = (s.toEager.step cx .index).err ∧
    (s.step cx .index).toEager.view = (s.toEager.step cx .index).view := by
  have hcells : (s.step cx .index).cells = s.cells := by
    simp [St.step, St.cells, Layer.cells, nodeCells]
  refine ⟨⟨hq.choices, by rw [hcells]; exact hq.holes, hq.nodup, hq.disjoint, hq.bound, hq.empty, hq.ordered,
    hq.qids⟩, rfl, ?_⟩
  rw [toEager_view]
  have h := toEager_view s
  simp only [Hasher.St.view, St.view, St.step, Hasher.St.step, List.map_cons, Prod.mk.injEq] at h ⊢
  exact ⟨h.1.symm, by rw [h.2]⟩

/-- The layer discipline the eager walk keeps (`PendOK.tail`): a scope with
    no deferred run has no tail. Pushing then appends at the end of the buffer. -/
def TailOK (s : St C) : Prop := ∀ l ∈ s.stack, l.pend = [] → l.tail = []

theorem pushQ_fields (s : St C) (c : Cell C) :
    (s.push c).queue = s.queue ∧ (s.push c).queuedEnd = s.queuedEnd ∧ (s.push c).jobs = s.jobs ∧
    (s.push c).choices = s.choices ∧ (s.push c).err = s.err ∧ (s.push c).nextJob = s.nextJob := by
  unfold St.push; split
  · exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  · split <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem eager_push_err (t : Hasher.St C) (c : Cell C) : (t.push c).err = t.err := by
  unfold Hasher.St.push; split
  · rfl
  · split <;> rfl

theorem cellsQ_push (s : St C) (c : Cell C) (hp : TailOK s) : (s.push c).cells = s.cells ++ [c] := by
  cases h : s.stack with
  | nil => simp [St.push, St.cells, h]
  | cons l ls =>
    by_cases hpend : l.pend = []
    · have htail : l.tail = [] := hp l (by rw [h]; exact List.mem_cons_self) hpend
      simp [St.push, St.cells, Layer.cells, nodeCells, h, hpend, htail]
    · simp [St.push, St.cells, Layer.cells, nodeCells, h, hpend]

/-- `leaf` pushes a ready cell on both machines; the holes stay where they
    are. -/
theorem step_sim_leaf (cx : Ctx C) (s : St C) (v : C) (hq : QueueOK s) (hp : TailOK s) :
    QueueOK (s.step cx (.leaf v)) ∧ (s.step cx (.leaf v)).err = (s.toEager.step cx (.leaf v)).err ∧
    (s.step cx (.leaf v)).toEager.view = (s.toEager.step cx (.leaf v)).view := by
  show QueueOK (s.push (.ready v)) ∧ (s.push (.ready v)).err = (s.toEager.push (.ready v)).err ∧
    (s.push (.ready v)).toEager.view = (s.toEager.push (.ready v)).view
  obtain ⟨f1, f2, f3, f4, f5, f6⟩ := pushQ_fields s (.ready v)
  have hcells := cellsQ_push s (.ready v) hp
  refine ⟨⟨f4.trans hq.choices, ?_, f1 ▸ hq.nodup, ?_, ?_, ?_, f1 ▸ hq.ordered,
    by intro q hmem; rw [f1] at hmem; rw [f6]; exact hq.qids q hmem⟩, ?_, ?_⟩
  · intro q hmem
    rw [f1] at hmem
    have hh := hq.holes q hmem
    have hlt : q.dst < s.cells.length := by
      rcases Nat.lt_or_ge q.dst s.cells.length with h | h
      · exact h
      · rw [List.getElem?_eq_none h] at hh; cases hh
    rw [hcells, List.getElem?_append_left hlt]; exact hh
  · intro q hmem j hj; rw [f1] at hmem; rw [f3] at hj; exact hq.disjoint q hmem j hj
  · intro q hmem; rw [f1] at hmem; rw [f2]; exact hq.bound q hmem
  · intro he; rw [f1] at he; rw [f2]; exact hq.empty he
  · rw [f5, eager_push_err]; rfl
  · rw [toEager_view, lazy_push_view, eager_push_view, toEager_view]

theorem eager_toEager_jobs (s : St C) : s.toEager.jobs = s.jobs := rfl
theorem eager_toEager_nextJob (s : St C) : s.toEager.nextJob = s.nextJob := rfl

/-- A small put leaves a hole and queues its value; the eager machine pushes
    the value. The queue discipline survives the new entry (its id is fresh
    by `QueueOK.qids` and `TopOK.ids`), and a flush, if the queue is full,
    keeps the view by `toEager_flushQueued`. -/
theorem step_sim_leafSmall (cx : Ctx C) (s : St C) (v : C) (wide async : Bool) (hq : QueueOK s)
    (hp : TailOK s) (ht : TopOK s.toEager) :
    QueueOK (s.step cx (.leafSmall v wide async)) ∧
    (s.step cx (.leafSmall v wide async)).err = (s.toEager.step cx (.leaf v)).err ∧
    (s.step cx (.leafSmall v wide async)).toEager.view = (s.toEager.step cx (.leaf v)).view := by
  -- the pushed-and-queued state before the possible flush
  let s1 := s.push (.hole v s.nextJob 0)
  let e : QEntry C := ⟨s1.nextJob, s.cells.length, v, if wide then 1 else 0⟩
  let s2 : St C := { s1 with queue := s1.queue ++ [e], nextJob := s1.nextJob + 1, queuedEnd := s.cells.length + 1 }
  have hstep : s.step cx (.leafSmall v wide async) =
      if s2.qcount (if wide then 1 else 0) ≥ cx.P.smallFlush ∧
        (s2.qcount (if wide then 1 else 0) > cx.P.cap ∨ !async) then s2.flushQueued else s2 := by
    first | rfl | (simp only [St.step, St.defer]; rfl)
  obtain ⟨f1, f2, f3, f4, f5, f6⟩ := pushQ_fields s (.hole v s.nextJob 0)
  have hid : s1.nextJob = s.nextJob := f6
  have hq2q : s2.queue = s.queue ++ [e] := by show s1.queue ++ [e] = _; rw [f1]
  have hq2j : s2.jobs = s.jobs := f3
  have hcells : s1.cells = s.cells ++ [.hole v s.nextJob 0] := cellsQ_push s _ hp
  have hlt : ∀ q ∈ s.queue, q.dst < s.cells.length := by
    intro q hmem
    have hh := hq.holes q hmem
    rcases Nat.lt_or_ge q.dst s.cells.length with h | h
    · exact h
    · rw [List.getElem?_eq_none h] at hh; cases hh
  have hq2 : QueueOK s2 := by
    refine ⟨f4.trans hq.choices, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
    · intro q hmem
      show s1.cells[q.dst]? = _
      rw [hcells]
      rw [hq2q] at hmem
      rcases List.mem_append.mp hmem with h | h
      · rw [List.getElem?_append_left (hlt q h)]; exact hq.holes q h
      · simp only [List.mem_singleton] at h; subst h
        show (s.cells ++ [.hole v s.nextJob 0])[s.cells.length]? = some (.hole v s1.nextJob 0)
        rw [List.getElem?_append_right (Nat.le_refl _), hid]
        simp
    · rw [hq2q, List.map_append]
      refine List.nodup_append.mpr ⟨hq.nodup, by simp, ?_⟩
      intro x hx y hy
      rw [List.map_cons, List.map_nil, List.mem_singleton] at hy
      subst hy
      show x ≠ s1.nextJob
      obtain ⟨q, hq', hid'⟩ := List.mem_map.mp hx
      have := hq.qids q hq'
      try simp only at hid'
      omega
    · intro q hmem j hj
      rw [hq2q] at hmem
      rw [hq2j] at hj
      rcases List.mem_append.mp hmem with h | h
      · exact hq.disjoint q h j hj
      · simp only [List.mem_singleton] at h; subst h
        have := ht.ids j (by rw [eager_toEager_jobs]; exact hj)
        rw [eager_toEager_nextJob] at this
        show s1.nextJob ≠ j.id
        omega
    · intro q hmem
      rw [hq2q] at hmem
      show q.dst < s.cells.length + 1
      rcases List.mem_append.mp hmem with h | h
      · have := hlt q h; omega
      · simp only [List.mem_singleton] at h; subst h
        show s.cells.length < s.cells.length + 1
        omega
    · intro h; rw [hq2q] at h; simp at h
    · rw [hq2q]
      refine List.pairwise_append.mpr ⟨hq.ordered, List.pairwise_singleton _ _, ?_⟩
      intro a ha b hb
      simp only [List.mem_singleton] at hb; subst hb
      exact hlt a ha
    · intro q hmem
      rw [hq2q] at hmem
      show q.id < s1.nextJob + 1
      rcases List.mem_append.mp hmem with h | h
      · have := hq.qids q h; omega
      · simp only [List.mem_singleton] at h; subst h
        show s1.nextJob < s1.nextJob + 1
        omega
  have hview2 : s2.toEager.view = (s.toEager.step cx (.leaf v)).view := by
    show s2.toEager.view = (s.toEager.push (.ready v)).view
    rw [toEager_view, eager_push_view, toEager_view]
    show s1.view = _
    rw [lazy_push_view]
    rfl
  have herr2 : s2.err = (s.toEager.step cx (.leaf v)).err := by
    show s1.err = (s.toEager.push (.ready v)).err
    rw [f5, eager_push_err]; rfl
  by_cases hc : s2.qcount (if wide then 1 else 0) ≥ cx.P.smallFlush ∧
      (s2.qcount (if wide then 1 else 0) > cx.P.cap ∨ !async)
  · rw [hstep, if_pos hc]
    obtain ⟨hv, he, _⟩ := toEager_flushQueued s2 hq2
    exact ⟨queueOK_flushQueued s2 hq2, he.trans herr2, hv.trans hview2⟩
  · rw [hstep, if_neg hc]
    exact ⟨hq2, herr2, hview2⟩

/-- The scope `startTree` opens. -/
def newLayer (t : TreeType) (packed : Bool) : Layer C :=
  { incremental := t ≠ TreeType.none, legacy := false, progressive := t == TreeType.progressive, packed := packed }

theorem newLayer_cells (t : TreeType) (packed : Bool) : (newLayer (C := C) t packed).cells = [] := rfl

/-- Without a pending run to flush, `startTree` only opens the scope (lazy). -/
theorem stepQ_startTree_noflush (cx : Ctx C) (s : St C) (t : TreeType) (packed : Bool)
    (hnf : ∀ l, s.stack.head? = some l → ¬(t ≠ TreeType.none ∧ l.pend ≠ [])) :
    s.step cx (.startTree t packed) = { s with stack := newLayer t packed :: s.stack } := by
  cases h : s.stack with
  | nil => simp [St.step, h, newLayer]
  | cons l ls =>
    have := hnf l (by rw [h]; rfl)
    simp [St.step, h, this, newLayer]

/-- Without a pending run to flush, `startTree` only opens the scope (eager). -/
theorem stepE_startTree_noflush (cx : Ctx C) (u : Hasher.St C) (t : TreeType) (packed : Bool)
    (hnf : ∀ l, u.stack.head? = some l → ¬(t ≠ TreeType.none ∧ l.pend ≠ [])) :
    u.step cx (.startTree t packed) = { u with stack := newLayer t packed :: u.stack } := by
  cases h : u.stack with
  | nil => simp [Hasher.St.step, h, newLayer]
  | cons l ls =>
    have := hnf l (by rw [h]; rfl)
    simp [Hasher.St.step, h, this, newLayer]

/-- The eager view's stack has the lazy stack's shape. -/
theorem toEager_stack_shapes (s : St C) : Layer.SameShapes s.stack s.toEager.stack := by
  have hl : (fillQueued s.queue s.cells).length = s.cells.length := fillQueued_length _ _
  have h := Hasher.St.setCells_spec
    ({ base := s.base, stack := s.stack, jobs := s.jobs, nextJob := s.nextJob, jobMaxEnd := s.jobMaxEnd,
       err := s.err, hashErr := s.hashErr } : Hasher.St C) (fillQueued s.queue s.cells) hl
  exact h.2.1

/-- `startTree` with nothing pending on the innermost scope: a new scope on
    both machines, nothing read. -/
theorem step_sim_startTree_noflush (cx : Ctx C) (s : St C) (t : TreeType) (packed : Bool) (hq : QueueOK s)
    (hnf : ∀ l, s.stack.head? = some l → ¬(t ≠ TreeType.none ∧ l.pend ≠ [])) :
    QueueOK (s.step cx (.startTree t packed)) ∧
    (s.step cx (.startTree t packed)).err = (s.toEager.step cx (.startTree t packed)).err ∧
    (s.step cx (.startTree t packed)).toEager.view = (s.toEager.step cx (.startTree t packed)).view := by
  have hnfE : ∀ l, s.toEager.stack.head? = some l → ¬(t ≠ TreeType.none ∧ l.pend ≠ []) := by
    intro l' hl'
    have hs := toEager_stack_shapes s
    cases h : s.stack with
    | nil =>
      rw [h] at hs
      cases h2 : s.toEager.stack with
      | nil => rw [h2] at hl'; cases hl'
      | cons _ _ => rw [h2] at hs; exact hs.elim
    | cons l ls =>
      cases h2 : s.toEager.stack with
      | nil => rw [h2] at hl'; cases hl'
      | cons l2 ls2 =>
        rw [h2] at hl'
        simp only [List.head?_cons, Option.some.injEq] at hl'
        subst hl'
        rw [h, h2] at hs
        have hp := hs.1.pend
        have hn := hnf l (by rw [h]; rfl)
        intro hc
        apply hn
        refine ⟨hc.1, ?_⟩
        intro he
        rw [he] at hp
        simp only [List.map_nil, List.map_eq_nil_iff] at hp
        exact hc.2 hp
  rw [stepQ_startTree_noflush cx s t packed hnf, stepE_startTree_noflush cx s.toEager t packed hnfE]
  have hcells : ({ s with stack := newLayer t packed :: s.stack } : St C).cells = s.cells := by
    simp [St.cells, newLayer_cells]
  refine ⟨⟨hq.choices, by rw [hcells]; exact hq.holes, hq.nodup, hq.disjoint, hq.bound, hq.empty, hq.ordered,
    hq.qids⟩, rfl, ?_⟩
  rw [toEager_view]
  have h := toEager_view s
  simp only [Hasher.St.view, St.view, List.map_cons, Prod.mk.injEq] at h ⊢
  exact ⟨h.1.symm, by rw [h.2]⟩

/-- `startTree` over a pending run: the synchronous flush of the run on
    both machines, after the lazy one flushes its queue. (Open.) -/
theorem step_sim_startTree_flush (cx : Ctx C) (s : St C) (t : TreeType) (packed : Bool) (hq : QueueOK s)
    (hp : TailOK s) (ht : TopOK s.toEager)
    (hf : ∃ l, s.stack.head? = some l ∧ t ≠ TreeType.none ∧ l.pend ≠ []) :
    QueueOK (s.step cx (.startTree t packed)) ∧
    (s.step cx (.startTree t packed)).err = (s.toEager.step cx (.startTree t packed)).err ∧
    (s.step cx (.startTree t packed)).toEager.view = (s.toEager.step cx (.startTree t packed)).view := by
  sorry

theorem step_sim_startTree (cx : Ctx C) (s : St C) (t : TreeType) (packed : Bool) (hq : QueueOK s)
    (hp : TailOK s) (ht : TopOK s.toEager) :
    QueueOK (s.step cx (.startTree t packed)) ∧
    (s.step cx (.startTree t packed)).err = (s.toEager.step cx (.startTree t packed)).err ∧
    (s.step cx (.startTree t packed)).toEager.view = (s.toEager.step cx (.startTree t packed)).view := by
  by_cases hf : ∃ l, s.stack.head? = some l ∧ t ≠ TreeType.none ∧ l.pend ≠ []
  · exact step_sim_startTree_flush cx s t packed hq hp ht hf
  · exact step_sim_startTree_noflush cx s t packed hq (fun l hl hc => hf ⟨l, hl, hc⟩)

/-- The remaining operations: the flush points and the commutation of the
    queued reductions with the eager ones. (Open.) -/
theorem step_sim_rest (cx : Ctx C) (s : St C) (op : Op C) (hq : QueueOK s) (hp : TailOK s)
    (ht : TopOK s.toEager) :
    QueueOK (s.step cx op) ∧ (s.step cx op).err = (s.toEager.step cx op.erase).err ∧
    (s.step cx op).toEager.view = (s.toEager.step cx op.erase).view := by
  sorry

/-- A step of the lazy machine: discipline kept, no violation, eager view
    stepped. -/
theorem step_sim (cx : Ctx C) (s : St C) (op : Op C) (hq : QueueOK s) (hp : TailOK s)
    (ht : TopOK s.toEager) :
    QueueOK (s.step cx op) ∧ (s.step cx op).err = (s.toEager.step cx op.erase).err ∧
    (s.step cx op).toEager.view = (s.toEager.step cx op.erase).view := by
  cases op with
  | index => exact step_sim_index cx s hq
  | leaf v => exact step_sim_leaf cx s v hq hp
  | leafSmall v wide async => exact step_sim_leafSmall cx s v wide async hq hp ht
  | startTree t packed => exact step_sim_startTree cx s t packed hq hp ht
  | _ => exact step_sim_rest cx s _ hq hp ht

end Ssz.HasherQ
