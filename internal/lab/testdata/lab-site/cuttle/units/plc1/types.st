(* The lab PLC's data types. They match process.types in ../../../site.yaml:
   the roles and faults named there are members here. *)

TYPE
  Motor : STRUCT
    StartCmd    : BOOL;   (* momentary: true, then false once the PLC has acted *)
    StopCmd     : BOOL;
    Running     : BOOL;   (* the PLC's run state *)
    RunFeedback : BOOL;   (* the starter's auxiliary contact *)
    Fault       : BOOL;
    FailToStart : BOOL;
  END_STRUCT;

  Analog : STRUCT
    Value     : REAL;
    LowScale  : REAL;
    HighScale : REAL;
    Hi        : BOOL;     (* above the high limit *)
  END_STRUCT;
END_TYPE
